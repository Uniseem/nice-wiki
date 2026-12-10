package main

import (
	"context"
	"net"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

func hermesCommand(ctx context.Context, assets, home, address string) (*exec.Cmd, error) {
	python := filepath.Join(assets, "python", "bin", "python3.12")
	_, port, err := net.SplitHostPort(strings.TrimPrefix(address, "http://"))
	if err != nil {
		return nil, err
	}
	profile := `(version 1)(deny default)(import "dyld-support.sb")
(allow process-info* (target self))
(allow process-exec (literal ` + strconv.Quote(python) + `))
(allow mach-lookup (global-name "com.apple.system.logger"))
(allow sysctl-read)
(allow file-read-metadata)
(allow file-read* (subpath "/System/Library") (subpath "/usr/lib") (subpath "/System/Volumes/Preboot/Cryptexes/OS")
  (literal "/dev/null") (literal "/dev/random") (literal "/dev/urandom") (literal "/private/etc/localtime")
  (subpath ` + strconv.Quote(assets) + `) (subpath ` + strconv.Quote(home) + `))
(allow file-write* (literal "/dev/null") (subpath ` + strconv.Quote(home) + `))
(allow network-outbound (remote ip ` + strconv.Quote("localhost:"+port) + `))`
	return exec.CommandContext(ctx, "/usr/bin/sandbox-exec", "-p", profile, python, filepath.Join(assets, "wiki_worker.py")), nil
}

func hermesSandboxChild(args []string) (bool, error) { return false, nil }
