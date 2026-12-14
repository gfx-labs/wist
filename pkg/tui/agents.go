package tui

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// pickProfile lists the configured profiles. Choosing one opens a window
// on it in a new pane (or tells the user how to start it).
func (u *UI) pickProfile() {
	var items []pickItem
	for _, name := range slices.Sorted(maps.Keys(u.cfg.Profiles)) {
		p := u.cfg.Profiles[name]
		items = append(items, pickItem{label: name, detail: strings.Join(p.Command, " "), value: name, current: name == u.opts.Profile.Name})
	}
	u.openPicker("profiles", items, 0, func(it pickItem) {
		args := u.profileArgs(it.value, u.opts.Cwd)
		if err := u.spawnPane(args); err != nil {
			u.info(fmt.Sprintf("%v\nrun it with: wist %s", err, shellJoin(args)))
		}
	})
}
