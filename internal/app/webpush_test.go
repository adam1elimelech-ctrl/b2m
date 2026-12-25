package app

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"math/big"
	"strings"
	"testing"
)

// decryptPush plays the browser side of RFC 8291, to prove encryptPush is correct.
func decryptPush(t *testing.T, ua *ecdh.PrivateKey, auth, body []byte) []byte {
	salt, idlen := body[:16], int(body[20])
	asPub, ct := body[21:21+idlen], body[21+idlen:]
	pub, err := ecdh.P256().NewPublicKey(asPub)
	if err != nil {
		t.Fatal(err)
	}
	shared, _ := ua.ECDH(pub)
	prkKey, _ := hkdf.Extract(sha256.New, shared, auth)
	ikm, _ := hkdf.Expand(sha256.New, prkKey, "WebPush: info\x00"+string(ua.PublicKey().Bytes())+string(asPub), 32)
	prk, _ := hkdf.Extract(sha256.New, ikm, salt)
	cek, _ := hkdf.Expand(sha256.New, prk, "Content-Encoding: aes128gcm\x00", 16)
	nonce, _ := hkdf.Expand(sha256.New, prk, "Content-Encoding: nonce\x00", 12)
	blk, _ := aes.NewCipher(cek)
	g, _ := cipher.NewGCM(blk)
	pt, err := g.Open(nil, nonce, ct, nil)
	if err != nil {
		t.Fatal("decrypt:", err)
	}
	if pt[len(pt)-1] != 2 {
		t.Fatal("missing delimiter")
	}
	return pt[:len(pt)-1]
}

func TestWebPushRoundTrip(t *testing.T) {
	ua, _ := ecdh.P256().GenerateKey(rand.Reader)
	auth := make([]byte, 16)
	_, _ = rand.Read(auth)
	msg := []byte(`{"title":"עדכון בחוק שהצבעת עליו"}`)
	body, err := encryptPush(ua.PublicKey().Bytes(), auth, msg)
	if err != nil {
		t.Fatal(err)
	}
	if got := decryptPush(t, ua, auth, body); string(got) != string(msg) {
		t.Fatalf("got %q", got)
	}
}

func TestVapidJWT(t *testing.T) {
	a := &App{Cfg: Config{HMACKey: []byte("0123456789abcdef0123456789abcdef")}}
	jwt, err := a.vapidJWT("https://fcm.googleapis.com")
	if err != nil {
		t.Fatal(err)
	}
	p := strings.Split(jwt, ".")
	sig, _ := base64.RawURLEncoding.DecodeString(p[2])
	sum := sha256.Sum256([]byte(p[0] + "." + p[1]))
	k := a.vapid()
	if !ecdsa.Verify(&k.priv.PublicKey, sum[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		t.Fatal("bad signature")
	}
	if pk, _ := base64.RawURLEncoding.DecodeString(k.public); len(pk) != 65 || pk[0] != 4 {
		t.Fatal("bad public key")
	}
}

func TestPushHostOK(t *testing.T) {
	for _, u := range []string{"https://fcm.googleapis.com/fcm/send/abc", "https://web.push.apple.com/QX", "https://updates.push.services.mozilla.com/wpush/v2/x", "https://db5p.notify.windows.com/w/?token=1"} {
		if !pushHostOK(u) {
			t.Error("should accept", u)
		}
	}
	for _, u := range []string{"http://fcm.googleapis.com/x", "https://evil.com/fcm.googleapis.com", "https://fcm.googleapis.com.evil.com/", "https://169.254.169.254/", "https://fcm.googleapis.com:8443/x"} {
		if pushHostOK(u) {
			t.Error("should reject", u)
		}
	}
}
