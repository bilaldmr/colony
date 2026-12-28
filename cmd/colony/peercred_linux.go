package main

import "syscall"

// sockUID is the uid of the peer of unix socket fd, from the kernel (SO_PEERCRED).
func sockUID(fd int) (int, error) {
	cred, err := syscall.GetsockoptUcred(fd, syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	if err != nil {
		return 0, err
	}
	return int(cred.Uid), nil
}
