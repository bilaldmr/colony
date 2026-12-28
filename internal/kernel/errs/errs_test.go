package errs

import (
	"errors"
	"testing"
)

func TestWrap(t *testing.T) {
	if Wrap("x", nil) != nil {
		t.Fatal("nil must stay nil")
	}
	err := Wrap("codebase a", ErrNotFound)
	if err.Error() != "codebase a: not found" {
		t.Errorf("got %q", err.Error())
	}
	if !errors.Is(err, ErrNotFound) || errors.Is(err, ErrExists) {
		t.Error("Is must see the wrapped sentinel only")
	}
	if !errors.Is(Wrap("b", err), ErrNotFound) {
		t.Error("double wrap lost sentinel")
	}
}
