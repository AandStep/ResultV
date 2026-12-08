package system

import (
	"errors"
	"fmt"
	"log"
	"os"
	"os/user"
	"path/filepath"
	"strconv"

	"golang.org/x/sys/unix"
)

// KeepInvokerOwnership repairs the profile before config initialization and
// hands back files created by the elevated session on graceful shutdown.
func KeepInvokerOwnership() func() {
	invoker := os.Getenv("RESULTV_INVOKER_UID")
	if !IsAdmin() || invoker == "" {
		return func() {}
	}
	account, err := user.LookupId(invoker)
	if err != nil || account.Uid == "0" || !filepath.IsAbs(account.HomeDir) {
		log.Printf("ResultV could not identify the macOS user for the elevated session")
		return func() {}
	}
	_ = os.Setenv("HOME", account.HomeDir)
	repair := func() {
		if err := repairDarwinProfile(invoker); err != nil {
			log.Printf("ResultV profile ownership repair: %v", err)
		}
	}
	repair()
	return repair
}

const profileOpenFlags = unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NOFOLLOW | unix.O_NONBLOCK

func repairDarwinProfile(invoker string) error {
	uid, err := strconv.Atoi(invoker)
	if err != nil || uid <= 0 || strconv.Itoa(uid) != invoker {
		return fmt.Errorf("invalid profile user ID")
	}
	account, err := user.LookupId(invoker)
	if err != nil {
		return err
	}
	gid, err := strconv.Atoi(account.Gid)
	if err != nil || gid < 0 || !filepath.IsAbs(account.HomeDir) {
		return fmt.Errorf("invalid profile user account")
	}
	fd, err := unix.Open(account.HomeDir, profileOpenFlags|unix.O_DIRECTORY, 0)
	if err != nil {
		return err
	}
	for _, component := range []string{"Library", "Application Support", "ResultV"} {
		next, err := unix.Openat(fd, component, profileOpenFlags|unix.O_DIRECTORY, 0)
		_ = unix.Close(fd)
		if errors.Is(err, unix.ENOENT) {
			return nil
		}
		if err != nil {
			return err
		}
		fd = next
	}
	return repairProfileEntry(os.NewFile(uintptr(fd), "ResultV"), uid, gid, true)
}

func repairProfileEntry(file *os.File, uid, gid int, directory bool) error {
	defer file.Close()
	var info unix.Stat_t
	if err := unix.Fstat(int(file.Fd()), &info); err != nil {
		return err
	}
	if info.Uid != 0 && int(info.Uid) != uid {
		return nil
	}
	mode := info.Mode & unix.S_IFMT
	if directory && mode != unix.S_IFDIR ||
		!directory && (mode != unix.S_IFREG || info.Nlink != 1 || info.Mode&(unix.S_ISUID|unix.S_ISGID) != 0) {
		return nil
	}
	if info.Uid == 0 {
		if err := file.Chown(uid, gid); err != nil {
			return err
		}
	}
	if !directory {
		return nil
	}
	entries, err := file.ReadDir(-1)
	if err != nil {
		return err
	}
	var repairErrors error
	for _, entry := range entries {
		if !entry.IsDir() && !entry.Type().IsRegular() {
			continue
		}
		flags := profileOpenFlags
		if entry.IsDir() {
			flags |= unix.O_DIRECTORY
		}
		child, err := unix.Openat(int(file.Fd()), entry.Name(), flags, 0)
		if errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ELOOP) {
			continue
		}
		if err == nil {
			err = repairProfileEntry(os.NewFile(uintptr(child), entry.Name()), uid, gid, entry.IsDir())
		}
		repairErrors = errors.Join(repairErrors, err)
	}
	return repairErrors
}
