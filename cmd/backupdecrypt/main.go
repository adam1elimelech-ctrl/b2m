// backupdecrypt turns a B2ME backup file from Cloud Storage back into gzipped JSON.
//
//	MASTER_KEY='...' go run ./cmd/backupdecrypt b2me-2026-12-26-0300.json.gz.enc
//
// writes b2me-2026-12-26-0300.json.gz next to it (every table as a JSON array).
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"strings"

	"github.com/adam1elimelech-ctrl/b2m/internal/app"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: MASTER_KEY=... backupdecrypt FILE.json.gz.enc")
		os.Exit(2)
	}
	var key []byte
	if b, err := hex.DecodeString(strings.TrimSpace(os.Getenv("BACKUP_KEY"))); err == nil && len(b) == 32 {
		key = b
	} else if m := strings.TrimSpace(os.Getenv("MASTER_KEY")); m != "" {
		s := sha256.Sum256([]byte("backup:" + m))
		key = s[:]
	} else {
		fmt.Fprintln(os.Stderr, "set MASTER_KEY (or BACKUP_KEY)")
		os.Exit(2)
	}
	in := os.Args[1]
	data, err := os.ReadFile(in)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	plain, err := app.OpenBackup(key, data)
	if err != nil {
		fmt.Fprintln(os.Stderr, "decrypt:", err)
		os.Exit(1)
	}
	out := strings.TrimSuffix(in, ".enc")
	if err := os.WriteFile(out, plain, 0o600); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println("wrote", out)
}
