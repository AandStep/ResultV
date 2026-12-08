package config

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestElevatedAtomicWriteRetainsProfileOwner(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires root to simulate an elevated macOS session")
	}
	const uid, gid = 501, 20
	dir := t.TempDir()
	if err := os.Chown(dir, uid, gid); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(dir, "proxy_config.json")
	for _, data := range []string{"first save", "second save"} {
		if err := writeFileAtomic(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		stat := info.Sys().(*syscall.Stat_t)
		if stat.Uid != uid || stat.Gid != gid || info.Mode().Perm() != 0o600 {
			t.Fatalf("file has owner %d:%d and permissions %o", stat.Uid, stat.Gid, info.Mode().Perm())
		}
	}
}
