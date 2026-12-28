package main

import "golang.org/x/sys/unix"

// sockUID is the uid of the peer of unix socket fd, from the kernel (LOCAL_PEERCRED).
func sockUID(fd int) (int, error) {
	cred, err := unix.GetsockoptXucred(fd, unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
	if err != nil {
		return 0, err
	}
	return int(cred.Uid), nil
}
