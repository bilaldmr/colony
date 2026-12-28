package wordpress

import (
	"bytes"
	"os"
	"testing"
)

func TestConfigPHP(t *testing.T) {
	if !bytes.HasPrefix(ConfigPHP, []byte("<?php")) {
		t.Errorf("ConfigPHP does not start with <?php: %.20q", ConfigPHP)
	}
	disk, err := os.ReadFile("colony-wp-config.php")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(disk, ConfigPHP) {
		t.Error("embedded copy differs from colony-wp-config.php")
	}
}
