package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

// auditPath is the append-only audit log of every colony command run as root
// or through the agent. Ship it (and the agent's journal) off the host.
var auditPath = "/var/log/colony/audit.log"

type auditEntry struct {
	Time     time.Time `json:"time"`
	User     string    `json:"user"`
	UID      int       `json:"uid"`
	Via      string    `json:"via"` // agent or local
	Role     string    `json:"role,omitempty"`
	Args     []string  `json:"args"`
	Exit     int       `json:"exit"`
	Denied   bool      `json:"denied,omitempty"`
	Duration string    `json:"duration"`
}

// audit appends e to auditPath and, for the agent, to stderr (its journal). Secrets
// never reach argv (colony secret reads stdin), so args are logged whole.
func audit(e auditEntry) {
	journal := e.Via == "agent"
	b, _ := json.Marshal(e) // plain fields: cannot fail
	b = append(b, '\n')
	if journal {
		os.Stderr.Write(b)
	}
	if err := os.MkdirAll(filepath.Dir(auditPath), 0o700); err != nil {
		return
	}
	f, err := os.OpenFile(auditPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	_, _ = f.Write(b) // auditing must never fail a command
	_ = f.Close()
}
