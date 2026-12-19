package main

import (
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/bjornaer/ymir/compiler/format"
	"github.com/bjornaer/ymir/compiler/load"
)

// cmdFmt rewrites files in the standard layout, printing the name of each one
// it changes. With -check it changes nothing and fails if it would have.
func cmdFmt(args []string) int {
	flags := flag.NewFlagSet("fmt", flag.ContinueOnError)
	check := flags.Bool("check", false, "list the files that are not formatted and exit 1; change nothing")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() == 0 {
		fmt.Fprint(os.Stderr, "usage: ymir fmt [-check] <file or directory>...\n")
		return 2
	}
	paths, code := sources(flags.Args(), ".ymr")
	if code != 0 {
		return code
	}
	for _, path := range paths {
		changed, failed := formatFile(path, !*check)
		if changed {
			fmt.Println(load.Display(path))
		}
		if failed || changed && *check {
			code = 1
		}
	}
	return code
}

func formatFile(path string, write bool) (changed, failed bool) {
	name, src, code := readSource(path)
	if code != 0 {
		return false, true
	}
	out, errs, err := format.Source(name, src)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ymir: %v\n", err)
		return false, true
	}
	if finish(errs) != 0 {
		return false, true
	}
	if out == src {
		return false, false
	}
	if write {
		if err := os.WriteFile(path, []byte(out), 0o666); err != nil {
			fmt.Fprintf(os.Stderr, "ymir: %v\n", err)
			return false, true
		}
	}
	return true, false
}

// sources expands directories into the files under them with a suffix. A file
// that is named is taken as it is. Finding none is a failure: the caller was
// asked to do something, and would do nothing.
func sources(args []string, suffix string) (paths []string, code int) {
	for _, arg := range args {
		info, err := os.Stat(arg)
		if err == nil && !info.IsDir() {
			paths = append(paths, arg)
			continue
		}
		if err == nil {
			err = filepath.WalkDir(arg, func(path string, d fs.DirEntry, err error) error {
				if err == nil && !d.IsDir() && strings.HasSuffix(path, suffix) {
					paths = append(paths, path)
				}
				return err
			})
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "ymir: %v\n", err)
			return nil, 1
		}
	}
	if len(paths) == 0 {
		fmt.Fprintf(os.Stderr, "ymir: no *%s files found\n", suffix)
		return nil, 1
	}
	return paths, 0
}
