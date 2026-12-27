package mobileui

import (
	"context"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
)

type sshSyncKeyEntryMobile struct {
	ID    string
	Name  string
	Value string
}

func (m *Mobile) sshSyncOptions(sourcePin string) clientcore.SSHProviderSyncOptions {
	var dirs []string
	if m.sshSyncDirsFn != nil {
		dirs = m.sshSyncDirsFn()
	}
	return clientcore.SSHProviderSyncOptions{
		CandidateLocalStateDirs: dirs,
		SourcePin:               sourcePin,
		CopyDefaultModel:        true,
	}
}

func (m *Mobile) openSSHProviderSyncPrompt(targetServerID string) {
	m.mu.Lock()
	src := m.sshSyncPrevCore
	m.sshSyncPrevCore = nil
	m.mu.Unlock()
	if src == nil {
		return
	}
	dst, err := m.core.Server(targetServerID)
	if err != nil {
		return
	}
	srcName := src.ID()
	if m.registry != nil {
		if entry, ok := m.registry.Get(src.ID()); ok && entry.Name != "" {
			srcName = entry.Name
		}
	}

	m.mu.Lock()
	m.sshSyncSeq++
	seq := m.sshSyncSeq
	if m.sshSyncCancel != nil {
		m.sshSyncCancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.sshSyncCancel = cancel
	m.sshSyncOpen = true
	m.sshSyncLoaded = false
	m.sshSyncPhase = "confirm"
	m.sshSyncSrcCore = src
	m.sshSyncSrcName = srcName
	m.sshSyncDstCore = dst
	m.sshSyncReport = nil
	m.sshSyncErr = ""
	m.sshSyncKeys = nil
	m.mu.Unlock()

	go func() {
		inspect := m.sshSyncInspectFn
		if inspect == nil {
			inspect = clientcore.InspectSSHProviderSync
		}
		n, localKeys, iErr := inspect(ctx, src.Connection(), m.sshSyncOptions(src.ID()))
		m.onMain(func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			if m.sshSyncSeq != seq {
				return
			}
			m.sshSyncLoaded = true
			m.sshSyncSrcCount = n
			m.sshSyncLocalKeys = localKeys
			if iErr != nil {
				m.sshSyncErr = iErr.Error()
				return
			}
			if n == 0 {
				m.sshSyncOpen = false
			}
		})
	}()
}

func (m *Mobile) closeSSHProviderSync() {
	m.mu.Lock()
	m.sshSyncSeq++
	cancel := m.sshSyncCancel
	m.sshSyncCancel = nil
	m.sshSyncOpen = false
	m.sshSyncPrevCore = nil
	for i := range m.sshSyncKeys {
		m.sshSyncKeys[i].Value = ""
	}
	m.sshSyncKeys = nil
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (m *Mobile) startSSHProviderSync() {
	m.mu.Lock()
	if m.sshSyncPhase != "confirm" || m.sshSyncSrcCore == nil || m.sshSyncDstCore == nil {
		m.mu.Unlock()
		return
	}
	src, dst := m.sshSyncSrcCore, m.sshSyncDstCore
	m.sshSyncPhase = "running"
	m.sshSyncErr = ""
	m.sshSyncSeq++
	seq := m.sshSyncSeq
	if m.sshSyncCancel != nil {
		m.sshSyncCancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.sshSyncCancel = cancel
	m.mu.Unlock()

	go func() {
		runFn := m.sshSyncRunFn
		if runFn == nil {
			runFn = clientcore.SyncSSHProviders
		}
		rep, rErr := runFn(ctx, src.Connection(), dst.Connection(), m.sshSyncOptions(src.ID()))
		m.onMain(func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			if m.sshSyncSeq != seq {
				return
			}
			m.sshSyncPhase = "done"
			m.sshSyncReport = rep
			m.sshSyncKeys = nil
			if rErr != nil {
				m.sshSyncErr = rErr.Error()
				return
			}
			if rep != nil {
				for _, it := range rep.Items {
					if it.NeedsKey {
						m.sshSyncKeys = append(m.sshSyncKeys, sshSyncKeyEntryMobile{ID: it.ID, Name: it.Name})
					}
				}
			}
		})
	}()
}

func (m *Mobile) saveSSHProviderSyncKeysAndClose() {
	m.mu.Lock()
	if m.sshSyncDstCore == nil {
		m.mu.Unlock()
		return
	}
	dst := m.sshSyncDstCore
	values := make(map[string]string, len(m.sshSyncKeys))
	for _, k := range m.sshSyncKeys {
		if strings.TrimSpace(k.Value) != "" {
			values[k.ID] = k.Value
		}
	}
	for i := range m.sshSyncKeys {
		m.sshSyncKeys[i].Value = ""
	}
	m.sshSyncSeq++
	seq := m.sshSyncSeq
	m.mu.Unlock()

	if len(values) == 0 {
		m.closeSSHProviderSync()
		return
	}
	go func() {
		saveFn := m.sshSyncSaveFn
		if saveFn == nil {
			saveFn = clientcore.SaveSSHProviderSyncKeys
		}
		_, err := saveFn(context.Background(), dst.Connection(), values)
		m.onMain(func() {
			m.mu.Lock()
			stale := m.sshSyncSeq != seq
			if !stale && err != nil {
				m.sshSyncErr = err.Error()
			}
			m.mu.Unlock()
			if !stale && err == nil {
				m.closeSSHProviderSync()
			}
		})
	}()
}

func (m *Mobile) sshProviderSyncSheet(c *ui.Context) {
	m.mu.Lock()
	wasOpen := m.sshSyncOpen
	phase := m.sshSyncPhase
	loaded := m.sshSyncLoaded
	localKeys := m.sshSyncLocalKeys
	srcName := m.sshSyncSrcName
	rep := m.sshSyncReport
	errText := m.sshSyncErr
	keyCount := len(m.sshSyncKeys)
	m.mu.Unlock()
	if !wasOpen {
		return
	}
	title := msg(c, "settings.ssh.sync.title", nil)
	if phase == "done" {
		title = msg(c, "settings.ssh.sync.doneTitle", nil)
	}
	openTarget := &m.sshSyncOpen // stable field pointer required by MobileSheet
	clientui.MobileSheet(c, openTarget, clientui.MobileSheetOptions{
		Detents:   []float32{0.86},
		Label:     title,
		NoDismiss: phase == "running",
	}, func() {
		ui.Column(c).FillWidth().Children(func() {
			ui.Row(c).Height(48).FillWidth().Padding(0, 16).AlignItems(ui.Center).Children(func() {
				ui.Text(c, title).FontSize(20 * clientui.TextScale(c)).FontWeight(600).Role(ui.RoleHeading).Level(2)
			})
			ui.Scroll(c.Key("ssh-sync-sheet-scroll")).Grow(1).FillWidth().Children(func() {
				ui.Column(c).Padding(4, 16, 24, 16).Gap(12).FillWidth().Children(func() {
					switch phase {
					case "running":
						ui.Text(c, msg(c, "settings.ssh.sync.running", nil)).FillWidth().
							FontSize(14 * clientui.TextScale(c)).TextColor(c.Theme().TextMuted)
					case "done":
						if rep != nil {
							ui.Text(c, msg(c, "settings.ssh.sync.summary", map[string]any{
								"created": rep.Created, "skipped": rep.SkippedExisting, "keys": rep.KeysCopied,
							})).FillWidth().FontSize(14 * clientui.TextScale(c))
							if rep.DefaultModelSet != "" {
								ui.Text(c, msg(c, "settings.ssh.sync.modelNote", map[string]any{"model": rep.DefaultModelSet})).
									FillWidth().FontSize(12 * clientui.TextScale(c)).TextColor(c.Theme().TextMuted)
							}
						}
						if keyCount > 0 {
							ui.Text(c, msg(c, "settings.ssh.sync.needsKeys", nil)).FillWidth().
								FontSize(14 * clientui.TextScale(c)).TextColor(c.Theme().TextMuted)
							for i := range m.sshSyncKeys {
								k := &m.sshSyncKeys[i]
								m.sshFieldMobile(c, "ssh-sync-key-"+k.ID,
									msg(c, "settings.ssh.sync.keyFor", map[string]any{"name": k.Name}), "", &k.Value, true)
							}
						}
					default:
						ui.Text(c, msg(c, "settings.ssh.sync.body", map[string]any{"source": srcName})).
							FillWidth().FontSize(14 * clientui.TextScale(c)).LineHeight(1.45)
						ui.Text(c, msg(c, "settings.ssh.sync.keysLocal", map[string]any{"count": localKeys})).
							FillWidth().FontSize(12 * clientui.TextScale(c)).TextColor(c.Theme().TextMuted)
						if localKeys == 0 {
							ui.Text(c, msg(c, "settings.ssh.sync.keysManual", nil)).
								FillWidth().FontSize(12 * clientui.TextScale(c)).TextColor(c.Theme().TextMuted)
						}
					}
					if errText != "" {
						ui.Text(c, msg(c, "settings.ssh.sync.err", map[string]any{"detail": errText})).
							FillWidth().FontSize(14 * clientui.TextScale(c)).TextColor(c.Theme().Danger).Role(ui.RoleAlert)
					}
					ui.Column(c).FillWidth().Gap(8).Children(func() {
						switch phase {
						case "running":
							if clientui.TouchButton(c, clientui.TouchButtonOptions{Key: "ssh-sync-cancel", Label: msg(c, "common.cancel", nil)}).FillWidth().Clicked() {
								m.closeSSHProviderSync()
							}
						case "done":
							if keyCount > 0 {
								if clientui.TouchButton(c, clientui.TouchButtonOptions{Key: "ssh-sync-save", Label: msg(c, "settings.ssh.sync.saveAndClose", nil), Primary: true}).FillWidth().Clicked() {
									m.saveSSHProviderSyncKeysAndClose()
								}
							}
							if clientui.TouchButton(c, clientui.TouchButtonOptions{Key: "ssh-sync-finish", Label: msg(c, "settings.ssh.sync.finish", nil), Primary: keyCount == 0}).FillWidth().Clicked() {
								m.closeSSHProviderSync()
							}
						default:
							if clientui.TouchButton(c, clientui.TouchButtonOptions{Key: "ssh-sync-accept", Label: msg(c, "settings.ssh.sync.accept", nil), Primary: true, Disabled: !loaded}).FillWidth().Clicked() {
								m.startSSHProviderSync()
							}
							if clientui.TouchButton(c, clientui.TouchButtonOptions{Key: "ssh-sync-skip", Label: msg(c, "settings.ssh.sync.skip", nil)}).FillWidth().Clicked() {
								m.closeSSHProviderSync()
							}
						}
					})
				})
			})
		})
	})
}
