package main

import (
	"strconv"
)

// Roles, from least to most. A user's role is the highest of the groups
// colony-viewer, colony-ops and colony-admin they are in; root is admin.
const (
	roleNone = iota
	roleViewer
	roleOps
	roleAdmin
)

var roleGroups = map[string]int{"colony-viewer": roleViewer, "colony-ops": roleOps, "colony-admin": roleAdmin}

var roleNames = []string{"none", "viewer", "ops", "admin"}

// commandRole is the role each command needs. Commands not listed need
// admin: whatever is added later is closed until someone opens it.
var commandRole = map[string]int{
	"colony":               roleViewer,
	"colony help":          roleViewer,
	"colony version":       roleViewer,
	"colony codebase list": roleViewer,
	"colony site list":     roleViewer,
	"colony site info":     roleViewer,
	"colony domain list":   roleViewer,
	"colony secret list":   roleViewer,
	"colony codebase add":  roleOps,
	"colony site create":   roleOps,
	"colony domain add":    roleOps,
	"colony domain remove": roleOps,
	"colony domain move":   roleOps,
	"colony deploy":        roleOps,
	"colony backup":        roleOps,
	// admin: site delete, site copy (replaces a live target), restore, drush, wp and app (run code in a site), secret set/rm,
	// codebase remove.
}

func requiredRole(commandPath string) int {
	if r, ok := commandRole[commandPath]; ok {
		return r
	}
	return roleAdmin
}

// userRole returns the login name and role of uid.
func userRole(uid int) (string, int) {
	u, err := lookupID(strconv.Itoa(uid))
	if err != nil {
		return "uid " + strconv.Itoa(uid), roleNone
	}
	if uid == 0 {
		return u.Username, roleAdmin
	}
	gids, err := groupIDs(u)
	if err != nil {
		return u.Username, roleNone
	}
	role := roleNone
	for _, gid := range gids {
		if g, err := lookupGroupID(gid); err == nil {
			role = max(role, roleGroups[g.Name])
		}
	}
	return u.Username, role
}
