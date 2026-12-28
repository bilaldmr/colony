package drupal

import (
	"bytes"
	"os"
	"testing"
)

func TestSettingsPHP(t *testing.T) {
	if !bytes.HasPrefix(SettingsPHP, []byte("<?php")) {
		t.Errorf("SettingsPHP does not start with <?php: %.20q", SettingsPHP)
	}
	disk, err := os.ReadFile("colony.settings.php")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(disk, SettingsPHP) {
		t.Error("embedded copy differs from colony.settings.php")
	}
}
