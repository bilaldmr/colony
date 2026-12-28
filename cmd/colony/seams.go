package main

import (
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"time"
)

// Seams: the host calls the CLI makes, swapped by tests.
var (
	geteuid       = os.Geteuid
	exit          = os.Exit
	command       = exec.CommandContext
	lookPath      = exec.LookPath
	chown         = os.Chown
	chmod         = os.Chmod
	executable    = os.Executable
	evalSymlinks  = filepath.EvalSymlinks
	lookupGroup   = user.LookupGroup
	lookupID      = user.LookupId
	lookupGroupID = user.LookupGroupId
	groupIDs      = (*user.User).GroupIds
	newOrch       = newOrchestrator
	newKube       = newKubernetes
	openApp       = loadApp
	listenUnix    = net.ListenUnix
	// migrateWhenUp waits this long for the database, retrying this often.
	migrateTimeout, migrateRetry = 5 * time.Minute, 2 * time.Second
	openStoreFn                  = openStore
	sockUIDFn                    = sockUID
)
