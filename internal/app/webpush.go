package app

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Web Push (RFC 8030) with VAPID (RFC 8292) and aes128gcm payload encryption (RFC 8291), using only the standard library.

type vapidKeys struct {
	priv   *ecdsa.PrivateKey
	public string // base64url, uncompressed point – the browser's applicationServerKey
}

var (
	vapidOnce sync.Once
	vapidK    vapidKeys
)

// vapid derives a stable key pair from the server secret, so no extra secret has to be stored.
func (a *App) vapid() vapidKeys {
	vapidOnce.Do(func() {
		for i := 0; ; i++ {
			d, err := hkdf.Key(sha256.New, a.Cfg.HMACKey, nil, fmt.Sprintf("b2me-vapid-%d", i), 32)
			if err != nil {
				panic(err)
			}
			k, err := ecdh.P256().NewPrivateKey(d)
			if err != nil {
				continue // scalar out of range, practically never
			}
			pub := k.PublicKey().Bytes()
			vapidK = vapidKeys{
				priv: &ecdsa.PrivateKey{
					PublicKey: ecdsa.PublicKey{Curve: elliptic.P256(), X: new(big.Int).SetBytes(pub[1:33]), Y: new(big.Int).SetBytes(pub[33:])},
					D:         new(big.Int).SetBytes(d),
				},
				public: base64.RawURLEncoding.EncodeToString(pub),
			}
			return
		}
	})
	return vapidK
}

func b64any(s string) ([]byte, error) {
	s = strings.TrimRight(strings.TrimSpace(s), "=")
	s = strings.NewReplacer("+", "-", "/", "_").Replace(s)
	return base64.RawURLEncoding.DecodeString(s)
}

// encryptPush builds an aes128gcm body for one subscription.
func encryptPush(p256dh, auth, plain []byte) ([]byte, error) {
	uaPub, err := ecdh.P256().NewPublicKey(p256dh)
	if err != nil {
		return nil, fmt.Errorf("bad p256dh: %w", err)
	}
	if len(auth) != 16 {
		return nil, errors.New("bad auth secret")
	}
	asPriv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	shared, err := asPriv.ECDH(uaPub)
	if err != nil {
		return nil, err
	}
	asPub := asPriv.PublicKey().Bytes()
	prkKey, err := hkdf.Extract(sha256.New, shared, auth)
	if err != nil {
		return nil, err
	}
	ikm, err := hkdf.Expand(sha256.New, prkKey, "WebPush: info\x00"+string(p256dh)+string(asPub), 32)
	if err != nil {
		return nil, err
	}
	salt := make([]byte, 16)
	_, _ = rand.Read(salt)
	prk, err := hkdf.Extract(sha256.New, ikm, salt)
	if err != nil {
		return nil, err
	}
	cek, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		return nil, err
	}
	nonce, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		return nil, err
	}
	blk, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	g, err := cipher.NewGCM(blk)
	if err != nil {
		return nil, err
	}
	ct := g.Seal(nil, nonce, append(append([]byte{}, plain...), 0x02), nil)
	var b bytes.Buffer
	b.Write(salt)
	_ = binary.Write(&b, binary.BigEndian, uint32(4096))
	b.WriteByte(byte(len(asPub)))
	b.Write(asPub)
	b.Write(ct)
	return b.Bytes(), nil
}

func (a *App) vapidJWT(aud string) (string, error) {
	k := a.vapid()
	enc := base64.RawURLEncoding
	hdr := enc.EncodeToString([]byte(`{"typ":"JWT","alg":"ES256"}`))
	cl, _ := json.Marshal(map[string]any{"aud": aud, "exp": time.Now().Add(12 * time.Hour).Unix(), "sub": "mailto:adam@adam1.co.il"})
	msg := hdr + "." + enc.EncodeToString(cl)
	sum := sha256.Sum256([]byte(msg))
	r, s, err := ecdsa.Sign(rand.Reader, k.priv, sum[:])
	if err != nil {
		return "", err
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return msg + "." + enc.EncodeToString(sig), nil
}

// Push services we accept subscriptions for (prevents using the server to call arbitrary URLs).
func pushHostOK(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || (u.Port() != "" && u.Port() != "443") {
		return false
	}
	h := strings.ToLower(u.Hostname())
	for _, ok := range []string{"fcm.googleapis.com", "android.googleapis.com", "updates.push.services.mozilla.com", "push.services.mozilla.com", "web.push.apple.com"} {
		if h == ok {
			return true
		}
	}
	return strings.HasSuffix(h, ".push.apple.com") || strings.HasSuffix(h, ".notify.windows.com") || strings.HasSuffix(h, ".push.services.mozilla.com")
}

var pushClient = &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

var errPushGone = errors.New("subscription gone")

// sendPush delivers one encrypted message. errPushGone means the subscription should be deleted.
func (a *App) sendPush(ctx context.Context, endpoint, p256dh, auth string, payload []byte, urgent bool) error {
	if !pushHostOK(endpoint) {
		return errPushGone
	}
	pk, err := b64any(p256dh)
	if err != nil {
		return errPushGone
	}
	ak, err := b64any(auth)
	if err != nil {
		return errPushGone
	}
	body, err := encryptPush(pk, ak, payload)
	if err != nil {
		return errPushGone
	}
	u, _ := url.Parse(endpoint)
	jwt, err := a.vapidJWT(u.Scheme + "://" + u.Host)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Encoding", "aes128gcm")
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("TTL", "86400")
	if urgent {
		req.Header.Set("Urgency", "high")
	} else {
		req.Header.Set("Urgency", "normal")
	}
	req.Header.Set("Authorization", "vapid t="+jwt+", k="+a.vapid().public)
	resp, err := pushClient.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	switch {
	case resp.StatusCode == 404 || resp.StatusCode == 410:
		return errPushGone
	case resp.StatusCode >= 300:
		return fmt.Errorf("push %d", resp.StatusCode)
	}
	return nil
}
