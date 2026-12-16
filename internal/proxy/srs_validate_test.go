package proxy

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestValidateSRSFileCachesAndInvalidatesOnRewrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "smart.srs")

	if err := CompileSmartSRS([]string{"example.com", "sub.example.org"}, path); err != nil {
		t.Fatalf("CompileSmartSRS: %v", err)
	}
	evictSRSValidationCache(path)

	if !validateSRSFile(path, minSmartSRSBytes) {
		t.Fatal("expected valid SRS to pass initial check")
	}
	if !validateSRSFile(path, minSmartSRSBytes) {
		t.Fatal("expected valid SRS to pass cached check")
	}

	// Overwrite with corrupt bytes and bump mtime so the cache invalidates.
	corrupt := make([]byte, 128)
	for i := range corrupt {
		corrupt[i] = 0xAB
	}
	if err := os.WriteFile(path, corrupt, 0o600); err != nil {
		t.Fatalf("WriteFile corrupt: %v", err)
	}
	future := time.Now().Add(5 * time.Second)
	_ = os.Chtimes(path, future, future)

	if validateSRSFile(path, minSmartSRSBytes) {
		t.Fatal("expected corrupt SRS rewrite to fail validation")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("expected corrupt SRS to be self-healed (removed), stat err=%v", err)
	}
}
