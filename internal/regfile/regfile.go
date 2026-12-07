// Package regfile reads whole files the command line names: public keys, a static repository's
// inputs and the files of its tree. One rule: the path is checked before it is opened, so a
// directory, a device or a FIFO is refused and never read (opening a FIFO would wait for a writer),
// and a file over its bound is refused by its size before a byte of it is read.
package regfile

import (
	"fmt"
	"io"
	"io/fs"
	"os"
)

// Read reads the regular file at path, of at most max bytes; a negative max is no bound. A link is
// followed to the file it names: these are the operator's own files. The check before the open only
// keeps a FIFO or a device from being opened; what is read is judged by the opened file itself, so
// /dev/stdin redirected from a regular file reads (there the path and the open file are two files).
func Read(path string, max int64) ([]byte, error) {
	return read(path, max, os.Stat, os.Open, false)
}

// ReadIn is Read for a file inside a root, by its name there. A link is not followed: it is refused
// as not a regular file.
func ReadIn(root *os.Root, name string, max int64) ([]byte, error) {
	return read(name, max, root.Lstat, root.Open, true)
}

// read: with same, the opened file must be the one the check saw (a tree's file is not swapped for
// a link between the two).
func read(name string, max int64, stat func(string) (fs.FileInfo, error), open func(string) (*os.File, error), same bool) ([]byte, error) {
	before, err := stat(name)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", name)
	}
	f, err := open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", name)
	}
	if same && !os.SameFile(before, fi) {
		return nil, fmt.Errorf("%s changed while it was opened", name)
	}
	if max >= 0 && fi.Size() > max {
		return nil, fmt.Errorf("%s is larger than %d bytes", name, max)
	}
	var r io.Reader = f
	if max >= 0 {
		r = io.LimitReader(f, max+1)
	}
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	if max >= 0 && int64(len(data)) > max {
		return nil, fmt.Errorf("%s is larger than %d bytes", name, max)
	}
	return data, nil
}
