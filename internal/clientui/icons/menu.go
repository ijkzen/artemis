package icons

import (
	"sync"

	"github.com/egoist/mygo"
)

// Menu rows show the same pictograms as their chips. MenuItem.Icon takes an
// image made once, not while the menu builds: the setters below rasterize
// the shared SVGs on first use and keep them.
var (
	menuIconOnce sync.Once
	menuIcons    struct {
		folder, bot, cpu, plus *mygo.MenuIcon
	}
)

func loadMenuIcons() {
	menuIcons.folder, _ = mygo.NewMenuIconSVG(Folder, true)
	menuIcons.bot, _ = mygo.NewMenuIconSVG(Bot, true)
	menuIcons.cpu, _ = mygo.NewMenuIconSVG(CPU, true)
	menuIcons.plus, _ = mygo.NewMenuIconSVG(Plus, true)
}

// MenuFolder is the folder row icon of the composer's project menu.
func MenuFolder() *mygo.MenuIcon {
	menuIconOnce.Do(loadMenuIcons)
	return menuIcons.folder
}

// MenuBot is the agent row icon of the composer's agent menu.
func MenuBot() *mygo.MenuIcon {
	menuIconOnce.Do(loadMenuIcons)
	return menuIcons.bot
}

// MenuCPU is the model row icon of the composer's model menu.
func MenuCPU() *mygo.MenuIcon {
	menuIconOnce.Do(loadMenuIcons)
	return menuIcons.cpu
}

// MenuPlus is the add-project row icon of the composer's project menu.
func MenuPlus() *mygo.MenuIcon {
	menuIconOnce.Do(loadMenuIcons)
	return menuIcons.plus
}
