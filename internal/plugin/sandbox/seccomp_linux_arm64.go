package sandbox

import (
	"golang.org/x/net/bpf"
	"golang.org/x/sys/unix"
)

const auditArch = unix.AUDIT_ARCH_AARCH64

func archPrelude(uint32) []bpf.Instruction { return nil }

// legacyMetadataSyscalls is empty: this architecture has only the newer forms of metadataSyscalls.
var legacyMetadataSyscalls []uintptr
