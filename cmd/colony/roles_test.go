package main

import (
	"os"
	"strconv"
	"testing"

	"github.com/spf13/cobra"
)

func walk(c *cobra.Command, f func(*cobra.Command)) {
	f(c)
	for _, s := range c.Commands() {
		walk(s, f)
	}
}

func TestRequiredRoleEveryCommand(t *testing.T) {
	want := map[string]int{
		"colony":               roleViewer,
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

		"colony codebase remove": roleAdmin,
		"colony site delete":     roleAdmin,
		"colony site copy":       roleAdmin,
		"colony restore":         roleAdmin,
		"colony drush":           roleAdmin,
		"colony wp":              roleAdmin,
		"colony app":             roleAdmin,
		"colony secret set":      roleAdmin,
		"colony secret rm":       roleAdmin,
		// the group commands are not listed: closed
		"colony codebase": roleAdmin,
		"colony site":     roleAdmin,
		"colony domain":   roleAdmin,
		"colony secret":   roleAdmin,
		// root-only, never served by the agent
		"colony init":         roleAdmin,
		"colony cluster-init": roleAdmin,
		"colony agent":        roleAdmin,
	}
	seen := map[string]bool{}
	walk(newRootCmd(true), func(c *cobra.Command) {
		p := c.CommandPath()
		seen[p] = true
		w, ok := want[p]
		if !ok {
			t.Errorf("command %q has no expected role: classify it", p)
			return
		}
		if got := requiredRole(p); got != w {
			t.Errorf("requiredRole(%q) = %s, want %s", p, roleNames[got], roleNames[w])
		}
	})
	for p := range want {
		if !seen[p] {
			t.Errorf("expected command %q is not in the tree", p)
		}
	}
}

func TestRequiredRoleUnknownIsAdmin(t *testing.T) {
	for _, p := range []string{"", "colony frobnicate", "colony site delete extra", "COLONY", "colony  site list"} {
		if got := requiredRole(p); got != roleAdmin {
			t.Errorf("requiredRole(%q) = %s, want admin", p, roleNames[got])
		}
	}
	if requiredRole("colony help") != roleViewer {
		t.Error("colony help is a viewer command")
	}
}

func TestRoleOrdering(t *testing.T) {
	if roleNone >= roleViewer || roleViewer >= roleOps || roleOps >= roleAdmin {
		t.Error("roles must be ordered least to most")
	}
	for g, r := range roleGroups {
		if g != "colony-"+roleNames[r] {
			t.Errorf("group %q maps to %s", g, roleNames[r])
		}
	}
}

func TestUserRole(t *testing.T) {
	// a uid nobody has
	name, role := userRole(2147480000)
	if role != roleNone || name != "uid 2147480000" {
		t.Errorf("unknown uid = %q, %s", name, roleNames[role])
	}
	// root is admin whatever groups it is in
	if name, role := userRole(0); role != roleAdmin || name == "" {
		t.Errorf("uid 0 = %q, %s", name, roleNames[role])
	}
	// the current user: root is admin; others hold a role only through a colony-* group,
	// which a development machine does not have
	uid := os.Getuid()
	name, role = userRole(uid)
	if name == "" {
		t.Errorf("no name for uid %d", uid)
	}
	if uid != 0 && role != roleNone {
		t.Errorf("uid %s unexpectedly has role %s", strconv.Itoa(uid), roleNames[role])
	}
}
