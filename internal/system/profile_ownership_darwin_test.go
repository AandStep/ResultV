package system

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

func TestRepairProfileOwnershipSkipsLinks(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires root to simulate a profile from an elevated session")
	}
	const uid, gid = 501, 20
	dir := t.TempDir()
	profile := filepath.Join(dir, "ResultV")
	if err := os.Mkdir(profile, 0o700); err != nil {
		t.Fatal(err)
	}
	settings := filepath.Join(profile, "proxy_config.json")
	outside := filepath.Join(dir, "outside")
	for _, file := range []string{settings, outside} {
		if err := os.WriteFile(file, []byte("unchanged"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(profile, "symlink")); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(outside, filepath.Join(profile, "hardlink")); err != nil {
		t.Fatal(err)
	}
	fd, err := unix.Open(profile, profileOpenFlags|unix.O_DIRECTORY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := repairProfileEntry(os.NewFile(uintptr(fd), "ResultV"), uid, gid, true); err != nil {
		t.Fatal(err)
	}
	for file, owner := range map[string]uint32{profile: uid, settings: uid, outside: 0} {
		info, err := os.Stat(file)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Sys().(*syscall.Stat_t).Uid; got != owner {
			t.Fatalf("%s has owner %d, want %d", file, got, owner)
		}
	}
	if data, err := os.ReadFile(settings); err != nil || string(data) != "unchanged" {
		t.Fatalf("read settings = %q, %v", data, err)
	}
}
