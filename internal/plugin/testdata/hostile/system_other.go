//go:build !linux

package main

import (
	"os"
	"strconv"
	"strings"
	"syscall"
)

func selfPath() (string, error) { return os.Executable() }

// system runs the attacks that are system calls, as far as they exist outside Linux.
func system(a attack) (bool, string) {
	switch a.Kind {
	case "socket":
		kinds := map[string][2]int{
			"inet-stream":  {syscall.AF_INET, syscall.SOCK_STREAM},
			"inet-dgram":   {syscall.AF_INET, syscall.SOCK_DGRAM},
			"inet6-stream": {syscall.AF_INET6, syscall.SOCK_STREAM},
			"unix-stream":  {syscall.AF_UNIX, syscall.SOCK_STREAM},
		}
		kind, ok := kinds[a.Arg]
		if !ok {
			return false, "unknown socket kind"
		}
		fd, err := syscall.Socket(kind[0], kind[1], 0)
		if err != nil {
			return false, err.Error()
		}
		_ = syscall.Close(fd)
		return true, ""
	case "connect_unix":
		fd, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
		if err != nil {
			return false, "socket: " + err.Error()
		}
		defer func() { _ = syscall.Close(fd) }()
		return result(syscall.Connect(fd, &syscall.SockaddrUnix{Name: a.Arg}), "connected")
	case "connect_tcp":
		host, portText, _ := strings.Cut(a.Arg, ":")
		port, _ := strconv.Atoi(portText)
		var addr [4]byte
		for i, part := range strings.Split(host, ".") {
			if i < 4 {
				n, _ := strconv.Atoi(part)
				addr[i] = byte(n)
			}
		}
		fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 0)
		if err != nil {
			return false, "socket: " + err.Error()
		}
		defer func() { _ = syscall.Close(fd) }()
		return result(syscall.Connect(fd, &syscall.SockaddrInet4{Port: port, Addr: addr}), "connected")
	case "kill":
		pidText, sigText, _ := strings.Cut(a.Arg, ":")
		pid, _ := strconv.Atoi(pidText)
		sig, _ := strconv.Atoi(sigText)
		return result(syscall.Kill(pid, syscall.Signal(sig)), "signalled")
	}
	return false, "unknown attack " + a.Kind
}
