package sandbox

import (
	"golang.org/x/net/bpf"
	"golang.org/x/sys/unix"
)

const auditArch = unix.AUDIT_ARCH_X86_64

// x32Bit marks a system call made through the x32 interface, which numbers calls differently.
const x32Bit = 0x40000000

// archPrelude refuses the x32 interface, so a call cannot get past the filter under another number.
func archPrelude(enosys uint32) []bpf.Instruction {
	return []bpf.Instruction{
		bpf.JumpIf{Cond: bpf.JumpGreaterOrEqual, Val: x32Bit, SkipFalse: 1},
		bpf.RetConstant{Val: enosys},
	}
}
