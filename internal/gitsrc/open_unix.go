//go:build unix

package gitsrc

import "syscall"

// openNoWait makes os.OpenFile fail on a symlink and return at once on a
// FIFO or device instead of waiting for the other end.
const openNoWait = syscall.O_NOFOLLOW | syscall.O_NONBLOCK
