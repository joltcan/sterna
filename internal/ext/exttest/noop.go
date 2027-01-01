// Package exttest holds what tests need and no binary links.
package exttest

import "github.com/joltcan/sterna/internal/ext"

// Noop implements ext.Extension and nothing else. It proves registration,
// reporting and refusal. It has no capability interface, so no hook can ever
// call it and it can put nothing on the air.
type Noop struct {
	Name string
	Kind ext.Kind
}

func (n Noop) Info() ext.Info {
	return ext.Info{Name: n.Name, Version: "0", Kind: n.Kind}
}
