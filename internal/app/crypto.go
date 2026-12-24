package app

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// newToken returns a random URL-safe token and its HMAC hash (only the hash is stored).
func (a *App) newToken() (string, []byte) {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	t := base64.RawURLEncoding.EncodeToString(b)
	return t, a.hash("tok:" + t)
}

func (a *App) hash(s string) []byte {
	m := hmac.New(sha256.New, a.Cfg.HMACKey)
	m.Write([]byte(s))
	return m.Sum(nil)
}

// sealPhone encrypts a phone number with AES-256-GCM.
func (a *App) sealPhone(phone string) ([]byte, error) {
	blk, err := aes.NewCipher(a.Cfg.PhoneKey)
	if err != nil {
		return nil, err
	}
	g, err := cipher.NewGCM(blk)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, g.NonceSize())
	_, _ = rand.Read(nonce)
	return g.Seal(nonce, nonce, []byte(phone), nil), nil
}

func (a *App) openPhone(enc []byte) (string, error) {
	blk, err := aes.NewCipher(a.Cfg.PhoneKey)
	if err != nil {
		return "", err
	}
	g, err := cipher.NewGCM(blk)
	if err != nil {
		return "", err
	}
	if len(enc) < g.NonceSize() {
		return "", errors.New("short ciphertext")
	}
	out, err := g.Open(nil, enc[:g.NonceSize()], enc[g.NonceSize():], nil)
	return string(out), err
}

// sealBytes / openBytes encrypt arbitrary data (uploaded documents) with AES-256-GCM.
func sealBytes(key, plain []byte) ([]byte, error) {
	blk, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	g, err := cipher.NewGCM(blk)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, g.NonceSize())
	_, _ = rand.Read(nonce)
	return g.Seal(nonce, nonce, plain, nil), nil
}

func openBytes(key, enc []byte) ([]byte, error) {
	blk, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	g, err := cipher.NewGCM(blk)
	if err != nil {
		return nil, err
	}
	if len(enc) < g.NonceSize() {
		return nil, errors.New("short ciphertext")
	}
	return g.Open(nil, enc[:g.NonceSize()], enc[g.NonceSize():], nil)
}

// docMime identifies an uploaded document by its first bytes; only images and PDF are accepted.
func docMime(b []byte) string {
	switch {
	case len(b) > 3 && b[0] == 0xFF && b[1] == 0xD8 && b[2] == 0xFF:
		return "image/jpeg"
	case len(b) > 8 && string(b[:8]) == "\x89PNG\r\n\x1a\n":
		return "image/png"
	case len(b) > 12 && string(b[:4]) == "RIFF" && string(b[8:12]) == "WEBP":
		return "image/webp"
	case len(b) > 12 && string(b[4:8]) == "ftyp" && (strings.HasPrefix(string(b[8:12]), "hei") || strings.HasPrefix(string(b[8:12]), "mif") || string(b[8:12]) == "heix"):
		return "image/heic"
	case len(b) > 5 && string(b[:5]) == "%PDF-":
		return "application/pdf"
	}
	return ""
}

// normalizeILPhone turns 050-1234567 / +972501234567 into +972501234567.
func normalizeILPhone(s string) (string, error) {
	var d strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			d.WriteRune(r)
		}
	}
	n := d.String()
	switch {
	case strings.HasPrefix(n, "972"):
		n = n[3:]
	case strings.HasPrefix(n, "0"):
		n = n[1:]
	}
	if len(n) != 9 || n[0] != '5' {
		return "", errf(400, "מספר נייד ישראלי לא תקין")
	}
	return "+972" + n, nil
}

// ---------- admin passwords: PBKDF2-SHA256 (Go standard library) ----------

const pbkdfIter = 600_000

func hashPassword(pw string) (string, error) {
	salt := make([]byte, 16)
	_, _ = rand.Read(salt)
	key, err := pbkdf2.Key(sha256.New, pw, salt, pbkdfIter, 32)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("pbkdf2-sha256$%d$%s$%s", pbkdfIter, hex.EncodeToString(salt), hex.EncodeToString(key)), nil
}

func checkPassword(stored, pw string) bool {
	p := strings.Split(stored, "$")
	if len(p) != 4 || p[0] != "pbkdf2-sha256" {
		return false
	}
	iter, err := strconv.Atoi(p[1])
	if err != nil {
		return false
	}
	salt, err1 := hex.DecodeString(p[2])
	want, err2 := hex.DecodeString(p[3])
	if err1 != nil || err2 != nil {
		return false
	}
	got, err := pbkdf2.Key(sha256.New, pw, salt, iter, len(want))
	return err == nil && subtle.ConstantTimeCompare(got, want) == 1
}
