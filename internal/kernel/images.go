package kernel

import (
	_ "embed"

	"gopkg.in/yaml.v3"
)

//go:embed images.yaml
var imagesYAML []byte

var images map[string]struct {
	Image string `yaml:"image"`
}

func init() { _ = yaml.Unmarshal(imagesYAML, &images) } // TestImages checks it

// Image is the pinned image of name in images.yaml ("" if none).
func Image(name string) string { return images[name].Image }
