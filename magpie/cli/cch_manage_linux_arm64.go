package cli

import (
	"net"
	"os"

	"golang.org/x/sys/unix"
)

func cchChannel(requested bool) (net.Conn, error) {
	if err := unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0); err != nil {
		return nil, err
	}
	if !requested {
		return nil, nil
	}
	const fd = 3
	typ, err := unix.GetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_TYPE)
	if err != nil || typ != unix.SOCK_STREAM {
		return nil, nil
	}
	peer, err := unix.Getpeername(fd)
	if _, ok := peer.(*unix.SockaddrUnix); err != nil || !ok {
		return nil, nil
	}
	cred, err := unix.GetsockoptUcred(fd, unix.SOL_SOCKET, unix.SO_PEERCRED)
	if err != nil || cred.Uid != 0 {
		return nil, nil
	}
	if _, err = unix.FcntlInt(fd, unix.F_SETFD, unix.FD_CLOEXEC); err != nil {
		unix.Close(fd)
		return nil, nil
	}
	original := os.NewFile(fd, "management")
	defer original.Close()
	conn, _ := net.FileConn(original)
	return conn, nil
}

func cchRoot(conn net.Conn) bool {
	sock, ok := conn.(*net.UnixConn)
	if !ok {
		return false
	}
	raw, err := sock.SyscallConn()
	if err != nil {
		return false
	}
	root := false
	err = raw.Control(func(fd uintptr) {
		cred, e := unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
		root = e == nil && cred.Uid == 0 && cred.Pid > 0
	})
	return err == nil && root
}
