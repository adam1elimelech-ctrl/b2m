package app

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"time"
)

// Backups: every 12 hours Cloud Scheduler calls /internal/cron/backup. The server writes every table
// of the database as JSON, gzips it, encrypts it with AES-256-GCM (a key derived from MASTER_KEY,
// so a copy of the file alone is useless), and stores it in a Cloud Storage bucket whose lifecycle
// rule deletes copies after 30 days. cmd/backupdecrypt turns a copy back into JSON.

const backupMaxBytes = 200 << 20

func (a *App) backupBucket() string {
	if b := os.Getenv("BACKUP_BUCKET"); b != "" {
		return b
	}
	return "b2me-518717-backups"
}

func (a *App) cronBackup(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Cron-Token") != a.CronToken() {
		fail(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(5 * time.Minute))
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 4*time.Minute)
	defer cancel()
	runID, _ := a.startRun(ctx, "backup")
	st, err := a.RunBackup(ctx)
	a.endRun(runID, st, err)
	if err != nil {
		a.Log.Error("backup", "event", "BACKUP_FAILED", "err", err)
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// RunBackup dumps, compresses, encrypts and uploads one copy.
func (a *App) RunBackup(ctx context.Context) (map[string]any, error) {
	rows, err := a.DB.QueryContext(ctx, `select table_name from information_schema.tables
		where table_schema='public' and table_type='BASE TABLE' order by table_name`)
	if err != nil {
		return nil, err
	}
	var tables []string
	for rows.Next() {
		var t string
		if rows.Scan(&t) == nil {
			tables = append(tables, t)
		}
	}
	rows.Close()

	var raw bytes.Buffer
	gz := gzip.NewWriter(&raw)
	fmt.Fprintf(gz, `{"created_at":%q,"tables":{`, time.Now().UTC().Format(time.RFC3339))
	counts := map[string]int{}
	for i, t := range tables {
		var data []byte
		var n int
		q := fmt.Sprintf(`select coalesce(json_agg(x), '[]'::json), count(*) from %q x`, t)
		if err := a.DB.QueryRowContext(ctx, q).Scan(&data, &n); err != nil {
			return nil, fmt.Errorf("table %s: %w", t, err)
		}
		if i > 0 {
			gz.Write([]byte(","))
		}
		name, _ := json.Marshal(t)
		gz.Write(name)
		gz.Write([]byte(":"))
		gz.Write(data)
		counts[t] = n
		if raw.Len() > backupMaxBytes {
			return nil, fmt.Errorf("backup is over %d MB; move to pg_dump", backupMaxBytes>>20)
		}
	}
	gz.Write([]byte("}}"))
	if err := gz.Close(); err != nil {
		return nil, err
	}
	enc, err := sealBackup(a.Cfg.BackupKey, raw.Bytes())
	if err != nil {
		return nil, err
	}
	name := "backups/b2me-" + time.Now().In(israel()).Format("2006-01-02-1504") + ".json.gz.enc"
	tok, err := gcpToken(ctx)
	if err != nil {
		return nil, err
	}
	u := "https://storage.googleapis.com/upload/storage/v1/b/" + url.PathEscape(a.backupBucket()) + "/o?uploadType=media&name=" + url.QueryEscape(name)
	req, _ := http.NewRequestWithContext(ctx, "POST", u, bytes.NewReader(enc))
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := (&http.Client{Timeout: 2 * time.Minute}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 2000))
		return nil, fmt.Errorf("storage %d: %s", resp.StatusCode, b)
	}
	return map[string]any{"file": name, "bytes": len(enc), "tables": len(tables), "rows": counts}, nil
}

// sealBackup encrypts with AES-256-GCM: "B2MEBK1" + nonce + ciphertext.
func sealBackup(key, plain []byte) ([]byte, error) {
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
	out := append([]byte("B2MEBK1"), nonce...)
	return g.Seal(out, nonce, plain, []byte("B2MEBK1")), nil
}

// OpenBackup reverses sealBackup; used by cmd/backupdecrypt.
func OpenBackup(key, data []byte) ([]byte, error) {
	if len(data) < 7 || string(data[:7]) != "B2MEBK1" {
		return nil, fmt.Errorf("not a B2ME backup file")
	}
	blk, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	g, err := cipher.NewGCM(blk)
	if err != nil {
		return nil, err
	}
	data = data[7:]
	if len(data) < g.NonceSize() {
		return nil, fmt.Errorf("short file")
	}
	return g.Open(nil, data[:g.NonceSize()], data[g.NonceSize():], []byte("B2MEBK1"))
}
