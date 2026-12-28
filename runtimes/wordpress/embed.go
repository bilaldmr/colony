// Package wordpress embeds the wp-config.php drop-in published as a Swarm config.
package wordpress

import _ "embed"

// ConfigPHP is colony-wp-config.php.
//
//go:embed colony-wp-config.php
var ConfigPHP []byte
