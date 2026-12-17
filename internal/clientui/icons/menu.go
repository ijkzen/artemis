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
		folder, bot, cpu, plus             *mygo.MenuIcon
		play, rotate, stop, continuePencil *mygo.MenuIcon
		pencil, trash, externalLink        *mygo.MenuIcon
	}
)

func loadMenuIcons() {
	menuIcons.folder, _ = mygo.NewMenuIconSVG(Folder, true)
	menuIcons.bot, _ = mygo.NewMenuIconSVG(Bot, true)
	menuIcons.cpu, _ = mygo.NewMenuIconSVG(CPU, true)
	menuIcons.plus, _ = mygo.NewMenuIconSVG(Plus, true)
	menuIcons.play, _ = mygo.NewMenuIconSVG(Play, true)
	menuIcons.rotate, _ = mygo.NewMenuIconSVG(RotateCcw, true)
	menuIcons.stop, _ = mygo.NewMenuIconSVG(CircleStop, true)
	menuIcons.continuePencil, _ = mygo.NewMenuIconSVG(CirclePlay, true)
	menuIcons.pencil, _ = mygo.NewMenuIconSVG(Pencil, true)
	menuIcons.trash, _ = mygo.NewMenuIconSVG(Trash, true)
	menuIcons.externalLink, _ = mygo.NewMenuIconSVG(ExternalLink, true)
}

// MenuPlay is the run action's menu icon.
func MenuPlay() *mygo.MenuIcon { menuIconOnce.Do(loadMenuIcons); return menuIcons.play }

// MenuRotateCcw is the restart action's menu icon.
func MenuRotateCcw() *mygo.MenuIcon { menuIconOnce.Do(loadMenuIcons); return menuIcons.rotate }

// MenuCircleStop is the pause action's menu icon.
func MenuCircleStop() *mygo.MenuIcon { menuIconOnce.Do(loadMenuIcons); return menuIcons.stop }

// MenuCirclePlay is the resume action's menu icon.
func MenuCirclePlay() *mygo.MenuIcon { menuIconOnce.Do(loadMenuIcons); return menuIcons.continuePencil }

// MenuPencil is the edit action's menu icon.
func MenuPencil() *mygo.MenuIcon { menuIconOnce.Do(loadMenuIcons); return menuIcons.pencil }

// MenuTrash is the delete action's menu icon.
func MenuTrash() *mygo.MenuIcon { menuIconOnce.Do(loadMenuIcons); return menuIcons.trash }

// MenuExternalLink is the open-session action's menu icon.
func MenuExternalLink() *mygo.MenuIcon { menuIconOnce.Do(loadMenuIcons); return menuIcons.externalLink }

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
