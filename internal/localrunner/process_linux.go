package localrunner

import "syscall"

// dieWithParent has the kernel kill the child when the server dies, besides the pipe that ends it everywhere.
func dieWithParent(attr *syscall.SysProcAttr) { attr.Pdeathsig = syscall.SIGKILL }
