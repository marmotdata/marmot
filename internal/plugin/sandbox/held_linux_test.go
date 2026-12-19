//go:build linux && (amd64 || arm64)

package sandbox

import (
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

// mapFilesReadable reports whether this process may follow the entries of map_files, which the kernel allows only with administrative rights, by measuring one of its own mappings.
func mapFilesReadable() bool {
	data, err := os.ReadFile("/proc/self/maps")
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(data), "\n") {
		if m, ok := parseMapping(line); ok {
			var stat unix.Stat_t
			return unix.Stat("/proc/self/map_files/"+m.addresses, &stat) == nil
		}
	}
	return false
}

// hasEffectiveCap reports whether this process holds the capability now.
func hasEffectiveCap(capability int) bool {
	data, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(data), "\n") {
		if rest, ok := strings.CutPrefix(line, "CapEff:"); ok {
			mask, err := strconv.ParseUint(strings.TrimSpace(rest), 16, 64)
			return err == nil && mask&(1<<capability) != 0
		}
	}
	return false
}

// hostReadsPluginProcesses reports whether this process may read a plugin's descriptors and mappings in /proc: always as an unprivileged user, whose plugins run as itself, and as root only with CAP_SYS_PTRACE, since its plugins run as nobody.
func hostReadsPluginProcesses() bool {
	return os.Geteuid() != 0 || hasEffectiveCap(unix.CAP_SYS_PTRACE)
}

// hostListsPluginDirectories reports whether this process may list a directory a plugin made unlistable: only as root with the capability to override file permissions, since otherwise the plugin owns the directory as much as the host does.
func hostListsPluginDirectories() bool {
	return os.Geteuid() == 0 && (hasEffectiveCap(unix.CAP_DAC_OVERRIDE) || hasEffectiveCap(unix.CAP_DAC_READ_SEARCH))
}

func TestParseMapping(t *testing.T) {
	m, ok := parseMapping("7f5dec2b3000-7f5dec2b4000 rw-s 00000000 00:01 6371                       /memfd:hostile (deleted)")
	require.True(t, ok)
	assert.Equal(t, "7f5dec2b3000-7f5dec2b4000", m.addresses)
	assert.Equal(t, fileKey{unix.Mkdev(0, 1), 6371}, m.key)
	assert.True(t, m.memoryFile)
	assert.True(t, m.deleted)

	m, ok = parseMapping("00400000-004a9000 r-xp 00000000 00:2f 77 /work/sandbox.test")
	require.True(t, ok)
	assert.Equal(t, "400000-4a9000", m.addresses, "the range as map_files names it, without the padding maps gives it")

	m, ok = parseMapping("55d0c0a00000-55d0c0a21000 r--p 00000000 fd:01 1234 /tmp/a file with spaces (deleted)")
	require.True(t, ok)
	assert.Equal(t, fileKey{unix.Mkdev(0xfd, 1), 1234}, m.key)
	assert.False(t, m.memoryFile)
	assert.True(t, m.deleted)

	for _, line := range []string{
		"7ffd1c5e1000-7ffd1c602000 rw-p 00000000 00:00 0                          [stack]",
		"7f0000000000-7f0000001000 rw-p 00000000 00:00 0",
		"VmFlags: rd wr sh mr mw me ms sd",
		"Pss:                   4 kB",
		"",
	} {
		_, ok := parseMapping(line)
		assert.False(t, ok, line)
	}
}

// The host's own count of a memory file it maps matches the file's full size, and the part of it its mapping shows is what is taken off the process's memory.
func TestHeldMemoryFileMapped(t *testing.T) {
	fd, err := unix.MemfdCreate("held-test", unix.MFD_CLOEXEC)
	require.NoError(t, err)
	defer func() { _ = unix.Close(fd) }()
	require.NoError(t, unix.Ftruncate(fd, 4<<20))
	mem, err := unix.Mmap(fd, 0, 4<<20, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
	require.NoError(t, err)
	defer func() { _ = unix.Munmap(mem) }()
	for i := 0; i < 1<<20; i += 4096 {
		mem[i] = 1
	}
	var stat unix.Stat_t
	require.NoError(t, unix.Fstat(fd, &stat))
	mapped := mappedMemoryFiles(strconv.Itoa(os.Getpid()), map[fileKey]bool{{stat.Dev, stat.Ino}: true})
	assert.Equal(t, uint64(1<<20), mapped, "the touched megabyte, which the process has to itself")
	assert.Equal(t, int64(1<<20), stat.Blocks*512, "the file holds only the pages written")
}
