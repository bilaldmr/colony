// Package traefik is the Traefik adapter: it renders the dynamic
// file-provider config colony.yml and writes it atomically.
package traefik

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/bilaldmr/colony/internal/routing"
)

// Resolver is the Traefik certificate resolver defined by the base stack.
const Resolver = "le"

// File is colony.yml at Path.
type File struct{ Path string }

// Publish renders routes and replaces the file; Traefik watches it.
func (f File) Publish(_ context.Context, routes []routing.Route) error {
	b, err := Render(routes, Resolver)
	if err != nil {
		return err
	}
	return WriteAtomic(f.Path, b)
}

// hostRule matches any of hosts.
func hostRule(hosts []string) (string, error) {
	hosts = slices.Sorted(slices.Values(hosts))
	rules := make([]string, len(hosts))
	for i, h := range hosts {
		if strings.Contains(h, "`") {
			return "", errors.New("invalid host " + strconv.Quote(h) + ": contains a backtick")
		}
		rules[i] = "Host(`" + h + "`)"
	}
	return strings.Join(rules, " || "), nil
}

// Render builds colony.yml. Codebases without hosts are omitted.
func Render(routes []routing.Route, resolver string) ([]byte, error) {
	routers := map[string]any{}
	services := map[string]any{}
	middlewares := map[string]any{}
	tls := map[string]any{"certResolver": resolver}
	for _, r := range routes {
		// r.Files is the public files URL of every site of the codebase. Each
		// site keeps its files in r.Files<site>/ of the codebase's files
		// directory; a per-site router rewrites the URL there, so URLs in
		// content do not carry the site name (a clone or a promoted copy
		// serves its own files) and one site cannot read another's through
		// its own host.
		var all []string
		for _, site := range slices.Sorted(maps.Keys(r.Sites)) {
			hosts := r.Sites[site]
			if len(hosts) == 0 {
				continue
			}
			rule, err := hostRule(hosts)
			if err != nil {
				return nil, err
			}
			all = append(all, hosts...)
			name := "files-" + site
			middlewares[name] = map[string]any{"replacePathRegex": map[string]any{
				"regex":       "^" + regexp.QuoteMeta(r.Files) + "(.*)",
				"replacement": r.Files + site + "/$1",
			}}
			routers[name] = map[string]any{
				"rule":        "(" + rule + ") && PathPrefix(`" + r.Files + "`)",
				"priority":    2, // over the codebase router
				"entryPoints": []string{"websecure"},
				"middlewares": []string{name},
				"service":     "cb-" + r.Codebase,
				"tls":         tls,
			}
		}
		if len(all) == 0 {
			continue
		}
		rule, _ := hostRule(all) // every host was checked above
		name := "cb-" + r.Codebase
		routers[name] = map[string]any{
			"rule":        rule,
			"priority":    1,
			"entryPoints": []string{"websecure"},
			"service":     name,
			"tls":         tls,
		}
		services[name] = map[string]any{
			"loadBalancer": map[string]any{
				"servers": []any{map[string]any{
					"url": "http://colony-" + name + ":" + strconv.Itoa(r.Port),
				}},
			},
		}
	}
	// Traefik refuses an http section without routers ("http cannot be a
	// standalone element"): with no routes the file is an empty mapping.
	doc := map[string]any{}
	if len(routers) > 0 {
		doc["http"] = map[string]any{"routers": routers, "services": services, "middlewares": middlewares}
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	// Neither can fail: plain maps into a bytes.Buffer.
	err := enc.Encode(doc)
	if err == nil {
		err = enc.Close()
	}
	return buf.Bytes(), err
}

// WriteAtomic writes data to path via a temp file in the same directory and a rename.
func WriteAtomic(path string, data []byte) (err error) {
	f, err := os.CreateTemp(filepath.Dir(path), ".colony-*.tmp")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			f.Close()
			os.Remove(f.Name())
		}
	}()
	_, err = f.Write(data)
	if err = errors.Join(err, f.Chmod(0o644), f.Sync(), f.Close()); err == nil {
		err = os.Rename(f.Name(), path)
	}
	return err
}
