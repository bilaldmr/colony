// Package drupal embeds the settings.php drop-in published as a Swarm config.
package drupal

import _ "embed"

// SettingsPHP is colony.settings.php.
//
//go:embed colony.settings.php
var SettingsPHP []byte
