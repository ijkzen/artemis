package ui

import (
	"context"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
)

type sshSyncKeyEntry struct {
	ID    string
	Name  string
	Value string
}

func (d *Desktop) sshSyncCandidates() []string {
	if d.sshSyncDirsFn != nil {
		return d.sshSyncDirsFn()
	}
	return []string{d.cfg.Managed.StateDir}
}

func (d *Desktop) sshSyncOptions(sourcePin string) clientcore.SSHProviderSyncOptions {
	return clientcore.SSHProviderSyncOptions{
		CandidateLocalStateDirs: d.sshSyncCandidates(),
		SourcePin:               sourcePin,
		CopyDefaultModel:        true,
	}
}

// openSSHProviderSyncPrompt runs on the UI thread after an SSH bootstrap
// lands on the newly paired Server. It asks before copying anything from
// the Server that was active when the SSH task started.
func (d *Desktop) openSSHProviderSyncPrompt(targetServerID string) {
	d.mu.Lock()
	src := d.sshSyncPrevCore
	d.sshSyncPrevCore = nil
	d.mu.Unlock()
	if src == nil {
		return
	}
	dst, err := d.core.Server(targetServerID)
	if err != nil {
		return
	}
	srcName := src.ID()
	if d.registry != nil {
		if entry, ok := d.registry.Get(src.ID()); ok && entry.Name != "" {
			srcName = entry.Name
		}
	}

	d.mu.Lock()
	d.sshSyncSeq++
	seq := d.sshSyncSeq
	if d.sshSyncCancel != nil {
		d.sshSyncCancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	d.sshSyncCancel = cancel
	d.sshSyncOpen = true
	d.sshSyncLoaded = false
	d.sshSyncPhase = "confirm"
	d.sshSyncSrcCore = src
	d.sshSyncSrcName = srcName
	d.sshSyncDstCore = dst
	d.sshSyncReport = nil
	d.sshSyncErr = ""
	d.sshSyncKeys = nil
	d.mu.Unlock()

	go func() {
		inspect := d.sshSyncInspectFn
		if inspect == nil {
			inspect = clientcore.InspectSSHProviderSync
		}
		n, localKeys, iErr := inspect(ctx, src.Connection(), d.sshSyncOptions(src.ID()))
		d.onMain(func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			if d.sshSyncSeq != seq {
				return
			}
			d.sshSyncLoaded = true
			d.sshSyncSrcCount = n
			d.sshSyncLocalKeys = localKeys
			if iErr != nil {
				d.sshSyncErr = iErr.Error()
				return
			}
			if n == 0 {
				d.sshSyncOpen = false
			}
		})
	}()
}

func (d *Desktop) closeSSHProviderSync() {
	d.mu.Lock()
	d.sshSyncSeq++
	cancel := d.sshSyncCancel
	d.sshSyncCancel = nil
	d.sshSyncOpen = false
	d.sshSyncPrevCore = nil
	for i := range d.sshSyncKeys {
		d.sshSyncKeys[i].Value = ""
	}
	d.sshSyncKeys = nil
	d.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (d *Desktop) startSSHProviderSync() {
	d.mu.Lock()
	if d.sshSyncPhase != "confirm" || d.sshSyncSrcCore == nil || d.sshSyncDstCore == nil {
		d.mu.Unlock()
		return
	}
	src, dst := d.sshSyncSrcCore, d.sshSyncDstCore
	d.sshSyncPhase = "running"
	d.sshSyncErr = ""
	d.sshSyncSeq++
	seq := d.sshSyncSeq
	if d.sshSyncCancel != nil {
		d.sshSyncCancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	d.sshSyncCancel = cancel
	d.mu.Unlock()

	go func() {
		runFn := d.sshSyncRunFn
		if runFn == nil {
			runFn = clientcore.SyncSSHProviders
		}
		rep, rErr := runFn(ctx, src.Connection(), dst.Connection(), d.sshSyncOptions(src.ID()))
		d.onMain(func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			if d.sshSyncSeq != seq {
				return
			}
			d.sshSyncPhase = "done"
			d.sshSyncReport = rep
			d.sshSyncKeys = nil
			if rErr != nil {
				d.sshSyncErr = rErr.Error()
				return
			}
			if rep != nil {
				for _, it := range rep.Items {
					if it.NeedsKey {
						d.sshSyncKeys = append(d.sshSyncKeys, sshSyncKeyEntry{ID: it.ID, Name: it.Name})
					}
				}
			}
		})
	}()
}

func (d *Desktop) saveSSHProviderSyncKeysAndClose() {
	d.mu.Lock()
	if d.sshSyncDstCore == nil {
		d.mu.Unlock()
		return
	}
	dst := d.sshSyncDstCore
	values := make(map[string]string, len(d.sshSyncKeys))
	for _, k := range d.sshSyncKeys {
		if strings.TrimSpace(k.Value) != "" {
			values[k.ID] = k.Value
		}
	}
	for i := range d.sshSyncKeys {
		d.sshSyncKeys[i].Value = ""
	}
	d.sshSyncSeq++
	seq := d.sshSyncSeq
	d.mu.Unlock()

	if len(values) == 0 {
		d.closeSSHProviderSync()
		return
	}
	go func() {
		saveFn := d.sshSyncSaveFn
		if saveFn == nil {
			saveFn = clientcore.SaveSSHProviderSyncKeys
		}
		_, err := saveFn(context.Background(), dst.Connection(), values)
		d.onMain(func() {
			d.mu.Lock()
			stale := d.sshSyncSeq != seq
			if !stale && err != nil {
				d.sshSyncErr = err.Error()
			}
			d.mu.Unlock()
			if !stale && err == nil {
				d.closeSSHProviderSync()
			}
		})
	}()
}

func (d *Desktop) sshProviderSyncDialog(c *ui.Context) {
	d.mu.Lock()
	open := d.sshSyncOpen
	phase := d.sshSyncPhase
	loaded := d.sshSyncLoaded
	srcCount := d.sshSyncSrcCount
	localKeys := d.sshSyncLocalKeys
	srcName := d.sshSyncSrcName
	rep := d.sshSyncReport
	errText := d.sshSyncErr
	keyCount := len(d.sshSyncKeys)
	d.mu.Unlock()
	if !open {
		return
	}
	t := c.Theme()
	title := msg(c, "settings.ssh.sync.title", nil)
	if phase == "done" {
		title = msg(c, "settings.ssh.sync.doneTitle", nil)
	}
	_, dismissed := clientui.Modal(c, "ssh-provider-sync", open, func() {
		settingsDialogFrame(c, func() {
			ui.Text(c, title).Bold().FontSize(clientui.SettingsTitleSize - 6).Role(ui.RoleHeading).Level(2)
			switch phase {
			case "running":
				ui.Text(c, msg(c, "settings.ssh.sync.running", nil)).FillWidth().
					FontSize(clientui.SettingsIntroSize).TextColor(t.TextMuted)
			case "done":
				if rep != nil {
					ui.Text(c, msg(c, "settings.ssh.sync.summary", map[string]any{
						"created": rep.Created, "skipped": rep.SkippedExisting, "keys": rep.KeysCopied,
					})).FillWidth().FontSize(clientui.SettingsIntroSize)
					if rep.DefaultModelSet != "" {
						ui.Text(c, msg(c, "settings.ssh.sync.modelNote", map[string]any{"model": rep.DefaultModelSet})).
							FillWidth().FontSize(12).TextColor(t.TextMuted)
					}
				}
				if keyCount > 0 {
					ui.Text(c, msg(c, "settings.ssh.sync.needsKeys", nil)).FillWidth().
						FontSize(clientui.SettingsIntroSize).TextColor(t.TextMuted)
					for i := range d.sshSyncKeys {
						k := &d.sshSyncKeys[i]
						ui.TextInput(c.Key("ssh-sync-key-"+k.ID), &k.Value).
							Label(msg(c, "settings.ssh.sync.keyFor", map[string]any{"name": k.Name})).
							Password().FillWidth()
					}
				}
			default:
				ui.Text(c, msg(c, "settings.ssh.sync.body", map[string]any{"source": srcName})).
					FillWidth().FontSize(clientui.SettingsIntroSize).LineHeight(1.5)
				ui.Text(c, msg(c, "settings.ssh.sync.keysLocal", map[string]any{"count": localKeys})).
					FillWidth().FontSize(12).TextColor(t.TextMuted)
				if localKeys == 0 || srcCount == 0 {
					ui.Text(c, msg(c, "settings.ssh.sync.keysManual", nil)).
						FillWidth().FontSize(12).TextColor(t.TextMuted)
				}
			}
			if errText != "" {
				ui.Text(c, msg(c, "settings.ssh.sync.err", map[string]any{"detail": errText})).
					FillWidth().FontSize(clientui.SettingsIntroSize).TextColor(t.Danger).Role(ui.RoleAlert)
			}
			ui.Row(c).Gap(clientui.Space8).Justify(ui.End).Children(func() {
				switch phase {
				case "running":
					if ui.Button(c.Key("ssh-sync-cancel"), msg(c, "common.cancel", nil)).Clicked() {
						d.closeSSHProviderSync()
					}
				case "done":
					if ui.Button(c.Key("ssh-sync-finish"), msg(c, "settings.ssh.sync.finish", nil)).Clicked() {
						d.closeSSHProviderSync()
					}
					if keyCount > 0 {
						if ui.PrimaryButton(c.Key("ssh-sync-save"), msg(c, "settings.ssh.sync.saveAndClose", nil)).Clicked() {
							d.saveSSHProviderSyncKeysAndClose()
						}
					}
				default:
					if ui.Button(c.Key("ssh-sync-skip"), msg(c, "settings.ssh.sync.skip", nil)).Clicked() {
						d.closeSSHProviderSync()
					}
					if ui.PrimaryButton(c.Key("ssh-sync-accept"), msg(c, "settings.ssh.sync.accept", nil)).
						Disabled(!loaded).Clicked() {
						d.startSSHProviderSync()
					}
				}
			})
		})
	})
	if dismissed {
		d.closeSSHProviderSync()
	}
}
