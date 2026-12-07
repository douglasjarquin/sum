package host

import (
	"golang.org/x/sys/unix"
	"net"
	"os"
)

func ownerPeer(conn *net.UnixConn) bool {
	raw, err := conn.SyscallConn()
	if err != nil {
		return false
	}
	var owner bool
	if err = raw.Control(func(fd uintptr) {
		cred, e := unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
		owner = e == nil && cred.Uid == uint32(os.Getuid())
	}); err != nil {
		return false
	}
	return owner
}
