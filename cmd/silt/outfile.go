package main

import (
	"os"
	"path/filepath"
	"strings"
)

// writeOut runs write against the file a fetch was told to create, and puts the result in place
// only once write succeeds. A fetch can fail after it has begun (a wrong key, a node that went
// away), and whatever was at path before must survive that: the bytes go to a temporary file
// beside it, which replaces path in one step at the end and is removed on failure.
//
// A path that is not an ordinary file (a pipe, /dev/stdout) has nothing to preserve and cannot be
// replaced, so it is written directly. A symbolic link is followed: its target is replaced.
func writeOut(path string, write func(*os.File) error) (err error) {
	// /dev/stdout can lead to an ordinary file when the shell redirects it. The shell holds that file
	// open, so it must be written, not replaced: decide by the name, before following links.
	device := strings.HasPrefix(path, "/dev/") || strings.HasPrefix(path, "/proc/")
	mode := os.FileMode(0)
	if real, rerr := filepath.EvalSymlinks(path); rerr == nil && !device {
		path = real
	}
	if st, serr := os.Stat(path); serr == nil {
		if device || !st.Mode().IsRegular() {
			f, oerr := os.OpenFile(path, os.O_WRONLY, 0)
			if oerr != nil {
				return oerr
			}
			if werr := write(f); werr != nil {
				f.Close()
				return werr
			}
			return f.Close()
		}
		// Replacing needs only the directory's permission, so ask for the file's own first: a
		// read-only file stays as it is.
		f, oerr := os.OpenFile(path, os.O_WRONLY, 0)
		if oerr != nil {
			return oerr
		}
		f.Close()
		mode = st.Mode().Perm()
	}
	// O_EXCL with the usual mode, so a new file gets the permissions the user's umask gives.
	tmp := path + ".silt-part"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o666)
	if os.IsExist(err) {
		// A fetch that was killed, or one still running, owns that name.
		f, err = os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".silt-part-*")
	}
	if err != nil {
		return err
	}
	tmp = f.Name()
	defer func() {
		if err != nil {
			f.Close()
			os.Remove(tmp)
		}
	}()
	if mode != 0 {
		if err = f.Chmod(mode); err != nil {
			return err
		}
	}
	if err = write(f); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
