package ui

import (
	"context"
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/clientui"
)

// openSSHDialog opens the SSH bootstrap modal from the Servers card menu.
// It only flips UI-thread state (safe inside a menu callback).
func (d *Desktop) openSSHDialog() {
	d.mu.Lock()
	if d.sshTask != nil {
		d.mu.Unlock()
		return
	}
	if d.sshForm.Port == "" {
		name := ""
		if u, err := user.Current(); err == nil {
			name = u.Username
		}
		d.sshForm = clientui.NewSSHFormDraft(name)
	}
	d.sshFormErr = nil
	d.sshRunErr = nil
	d.sshOpen = true
	d.mu.Unlock()
	d.loadSSHConfigAsync()
}

func (d *Desktop) sshConfigPaths() (configPath, home string) {
	d.mu.Lock()
	overridePath, overrideHome := d.sshConfigPath, d.sshConfigHome
	d.mu.Unlock()
	if overrideHome != "" {
		home = overrideHome
	} else {
		home, _ = os.UserHomeDir()
	}
	if overridePath != "" {
		return overridePath, home
	}
	if home == "" {
		return "", ""
	}
	return filepath.Join(home, ".ssh", "config"), home
}

func (d *Desktop) loadSSHConfigAsync() {
	configPath, home := d.sshConfigPaths()
	if configPath == "" || home == "" {
		return
	}
	d.mu.Lock()
	if d.sshConfigLoading || d.sshConfigLoadedFor == configPath {
		d.mu.Unlock()
		return
	}
	d.sshConfigLoading = true
	d.sshConfigSeq++
	seq := d.sshConfigSeq
	d.mu.Unlock()
	go func() {
		entries, err := clientcore.LoadSSHConfigHosts(configPath, home)
		d.onMain(func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			if d.sshConfigSeq != seq {
				return
			}
			d.sshConfigLoading = false
			if err != nil {
				d.sshConfigEntries = nil
				return
			}
			d.sshConfigEntries = entries
			d.sshConfigLoadedFor = configPath
		})
	}()
}

func (d *Desktop) applySSHConfigSelection(alias string) {
	d.mu.Lock()
	var chosen *clientcore.SSHConfigEntry
	for i := range d.sshConfigEntries {
		if d.sshConfigEntries[i].Alias == alias {
			e := d.sshConfigEntries[i]
			chosen = &e
			break
		}
	}
	if chosen == nil || d.sshTask != nil {
		d.mu.Unlock()
		return
	}
	d.sshConfigSelected = chosen.Alias
	d.sshForm.Host = chosen.HostName
	d.sshForm.Port = strconv.Itoa(chosen.Port)
	if chosen.User != "" {
		d.sshForm.User = chosen.User
	}
	d.sshForm.ProxyJump = chosen.ProxyJump
	d.sshForm.ProxyCommand = chosen.ProxyCommand
	d.sshFormErr = nil
	d.sshRunErr = nil
	keyPath := chosen.IdentityFile
	if keyPath == "" {
		if d.sshForm.AuthMode == clientcore.SSHAuthKey {
			d.sshForm.AuthMode = clientcore.SSHAuthPassword
		}
		d.sshForm.PrivateKeyPEM = ""
		d.sshForm.KeyFileName = ""
		d.sshKeySeq++
		d.sshKeyBusy = false
		d.mu.Unlock()
		return
	}
	d.sshForm.AuthMode = clientcore.SSHAuthKey
	d.sshForm.KeyFileName = filepath.Base(keyPath)
	d.sshKeySeq++
	seq := d.sshKeySeq
	d.sshKeyBusy = true
	d.sshKeyPending = false
	d.mu.Unlock()
	go func() {
		pem, err := clientui.ReadSSHPrivateKeyFile(keyPath, false) // user key: never remove
		d.onMain(func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			if d.sshKeySeq != seq {
				return
			}
			d.sshKeyBusy = false
			d.sshKeyPending = true
			d.sshKeyPendingPEM = pem
			d.sshKeyPendingName = filepath.Base(keyPath)
			d.sshKeyPendingErr = err != nil
		})
	}()
}

// applySSHWorkerResults runs on the UI thread before binding inputs so worker
// goroutines never mutate *string fields bound to TextInput widgets.
func (d *Desktop) applySSHWorkerResults() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.sshKeyPending {
		return
	}
	d.sshKeyPending = false
	if d.sshKeyPendingErr {
		d.sshFormErr = &clientcore.SSHError{Kind: clientcore.SSHErrInvalidSpec, Detail: "private_key"}
		return
	}
	d.sshForm.PrivateKeyPEM = d.sshKeyPendingPEM
	d.sshForm.KeyFileName = d.sshKeyPendingName
	d.sshForm.AuthMode = clientcore.SSHAuthKey
}

// cancelSSHTaskAndClose cancels any active worker and clears secrets in the
// memory-only form. It never holds mu while calling task.Cancel.
func (d *Desktop) cancelSSHTaskAndClose() {
	d.mu.Lock()
	if !d.sshOpen && d.sshTask == nil {
		d.mu.Unlock()
		return
	}
	task := d.sshTask
	d.sshTask = nil
	d.sshOpen = false
	d.sshSeq++
	d.sshKeySeq++
	d.sshKeyBusy = false
	d.sshFormErr = nil
	d.sshRunErr = nil
	d.sshRelayKey = ""
	d.sshRelayURL = ""
	d.sshForm.ClearSecrets()
	d.mu.Unlock()
	if task != nil {
		task.Cancel()
	}
}

func (d *Desktop) backToSSHForm() {
	d.mu.Lock()
	task := d.sshTask
	d.sshTask = nil
	d.sshRunErr = nil
	d.sshFormErr = nil
	d.mu.Unlock()
	if task != nil {
		task.Cancel()
	}
}

func (d *Desktop) startSSHTask() {
	prevCore, _, _ := d.activeServer()
	d.mu.Lock()
	if d.sshTask != nil || !d.sshOpen {
		d.mu.Unlock()
		return
	}
	formCopy := d.sshForm
	spec, err := formCopy.Spec()
	if err != nil {
		d.sshFormErr = err
		d.mu.Unlock()
		return
	}
	if formCopy.ProxyJump != "" {
		cfgEntries := append([]clientcore.SSHConfigEntry(nil), d.sshConfigEntries...)
		jumps, jerr := clientcore.ResolveSSHProxyJump(formCopy.ProxyJump, cfgEntries)
		if jerr != nil {
			d.sshFormErr = jerr
			d.mu.Unlock()
			return
		}
		spec.JumpHops = jumps
	}
	factory := d.sshTaskFactory
	if factory == nil {
		factory = func(opts clientcore.SSHTaskOptions, s clientcore.SSHConnectSpec) (clientui.SSHTaskRunner, error) {
			return clientcore.NewSSHTask(opts, s)
		}
	}
	kh := d.sshKnownHosts
	store := d.secrets()
	runner, err := factory(clientcore.SSHTaskOptions{
		KnownHosts: kh,
		ClientKind: clientkit.KindDesktop,
		OnChange:   func() { d.onMain(func() {}) },
		ResolvePreferredRelayURL: func() string {
			if prevCore == nil {
				return ""
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			return clientcore.SSHCurrentRelayURL(ctx, prevCore.Connection())
		},
		LookupRelayEnrollKey: func(normURL string) (string, bool) {
			v, ok := store.Get(clientcore.SSHRelayEnrollStoreKey(normURL))
			return v, ok && strings.TrimSpace(v) != ""
		},
		SaveRelayEnrollKey: func(normURL, key string) {
			_ = store.Put(clientcore.SSHRelayEnrollStoreKey(normURL), key)
		},
		ForgetRelayEnrollKey: func(normURL string) {
			_ = store.Delete(clientcore.SSHRelayEnrollStoreKey(normURL))
		},
	}, spec)
	if err != nil {
		d.sshFormErr = err
		d.mu.Unlock()
		return
	}
	d.sshTask = runner
	d.sshSyncPrevCore = prevCore
	d.sshFormErr = nil
	d.sshRunErr = nil
	d.sshSeq++
	seq := d.sshSeq
	d.mu.Unlock()
	go d.runSSHTask(runner, seq, spec)
}

func (d *Desktop) runSSHTask(runner clientui.SSHTaskRunner, seq uint64, _ clientcore.SSHConnectSpec) {
	res, err := runner.Run(context.Background())
	if err == nil && res != nil {
		serverID, addErr := d.AddServer(AddServerSpec{
			Name: res.Name, Endpoint: res.Endpoint, Pin: res.Pin, Token: res.Token,
			DeviceID: res.DeviceID, Link: res.Link, RelayID: res.RelayID, RelayTicket: res.RelayTicket,
		})
		if addErr != nil {
			err = addErr
		} else {
			d.onMain(func() {
				d.mu.Lock()
				current := d.sshTask == runner && d.sshSeq == seq
				if current {
					d.sshTask = nil
					d.sshOpen = false
					d.sshFormErr = nil
					d.sshRunErr = nil
					d.sshRelayURL = ""
					d.sshRelayKey = ""
					d.sshForm.ClearSecrets()
				}
				d.mu.Unlock()
				if current {
					d.closeSettings()
					d.selectServer(serverID)
					d.openSSHProviderSyncPrompt(serverID)
				}
			})
			return
		}
	}
	d.mu.Lock()
	if d.sshTask == runner && d.sshSeq == seq {
		d.sshRunErr = err
	}
	d.mu.Unlock()
	d.onMain(func() {})
}

func (d *Desktop) pickSSHPrivateKey() {
	d.mu.Lock()
	if d.sshKeyBusy || d.sshTask != nil {
		d.mu.Unlock()
		return
	}
	d.sshKeySeq++
	seq := d.sshKeySeq
	d.sshKeyBusy = true
	d.sshFormErr = nil
	openFn := d.sshOpenFile
	if openFn == nil {
		openFn = mygo.Dialog.Open
	}
	d.mu.Unlock()

	opts := mygo.OpenDialogOptions{
		Parent:          d.win,
		Title:           msgNow("settings.ssh.keyLabel", nil),
		ButtonLabel:     msgNow("settings.ssh.pickKey", nil),
		ShowHiddenFiles: true,
	}
	go func() {
		paths, err := openFn(opts)
		if err != nil || len(paths) == 0 {
			d.onMain(func() {
				d.mu.Lock()
				if d.sshKeySeq == seq {
					d.sshKeyBusy = false
				}
				d.mu.Unlock()
			})
			return
		}
		chosen := paths[0]
		pem, readErr := clientui.ReadSSHPrivateKeyFile(chosen, runtime.GOOS == "android" || runtime.GOOS == "ios")
		d.onMain(func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			if d.sshKeySeq != seq || !d.sshOpen {
				return
			}
			d.sshKeyBusy = false
			if readErr != nil {
				d.sshFormErr = &clientcore.SSHError{Kind: clientcore.SSHErrInvalidSpec, Detail: "private_key"}
				return
			}
			d.sshForm.PrivateKeyPEM = pem
			d.sshForm.KeyFileName = filepath.Base(chosen)
			d.sshFormErr = nil
		})
	}()
}

func (d *Desktop) sshEnsureKnownHostsLocked() {
	if d.sshKnownHosts == nil && d.registry != nil {
		if kh, err := clientcore.OpenSSHKnownHosts(clientcore.SSHKnownHostsPathForRegistry(d.registry)); err == nil {
			d.sshKnownHosts = kh
		}
	}
}

func (d *Desktop) sshServerDialog(c *ui.Context) {
	d.applySSHWorkerResults()
	d.sshEnsureKnownHostsLocked()
	d.mu.Lock()
	open := d.sshOpen
	task := d.sshTask
	formErr := d.sshFormErr
	runErr := d.sshRunErr
	keyBusy := d.sshKeyBusy
	d.mu.Unlock()
	if !open {
		return
	}

	title := msg(c, "settings.ssh.title", nil)
	panel, dismissed := clientui.Modal(c, "servers-ssh", open, func() {
		_, winH := c.Size()
		ui.Scroll(c.Key("ssh-modal-scroll")).FillWidth().MaxHeight(winH - 120).Children(func() {
			ui.Column(c).FillWidth().Gap(clientui.Space12).Children(func() {
				ui.Text(c, title).Bold().FontSize(15).Role(ui.RoleHeading).Level(2).Label(title)
				switch task {
				case nil:
					d.renderSSHFormDesktop(c, formErr, keyBusy)
				default:
					snap := task.Snapshot()
					switch {
					case snap.WaitingFor == clientcore.SSHPromptHostKey && snap.HostKey != nil:
						d.renderSSHHostKeyDesktop(c, task, snap)
					case snap.WaitingFor == clientcore.SSHPromptOverwrite && snap.Overwrite != nil:
						d.renderSSHOverwriteDesktop(c, task, snap)
					case snap.WaitingFor == clientcore.SSHPromptKeyboard && snap.Keyboard != nil:
						d.renderSSHKeyboardDesktop(c, task, snap)
					case snap.WaitingFor == clientcore.SSHPromptRelay && snap.Relay != nil:
						d.renderSSHRelayDesktop(c, task, snap)
					case snap.Stage == clientcore.SSHStageFailed || runErr != nil:
						errText := ""
						if snap.ErrorKind != "" {
							errText = clientui.SSHErrorText(c, snap.ErrorKind, snap.ErrorDetail)
						} else {
							var se *clientcore.SSHError
							if errors.As(runErr, &se) {
								errText = clientui.SSHErrorText(c, se.Kind, se.Detail)
							}
							if errText == "" {
								errText = clientui.SSHErrorText(c, clientcore.SSHErrInternal, "")
							}
						}
						ui.Text(c, errText).FillWidth().FontSize(13).TextColor(c.Theme().Danger).Role(ui.RoleAlert).Label(errText)
						ui.Row(c).Gap(clientui.Space8).Children(func() {
							if ui.Button(c.Key("ssh-back-form"), msg(c, "settings.ssh.back", nil)).Clicked() {
								d.backToSSHForm()
							}
							if ui.Button(c.Key("ssh-close-failed"), msg(c, "common.close", nil)).Clicked() {
								d.cancelSSHTaskAndClose()
							}
						})
					default:
						d.renderSSHWorkingDesktop(c, snap)
					}
				}
			})
		})
	})
	panel.Width(560).Label(title)
	if dismissed {
		d.cancelSSHTaskAndClose()
	}
}

func (d *Desktop) renderSSHConfigSelectDesktop(c *ui.Context) {
	d.mu.Lock()
	entries := append([]clientcore.SSHConfigEntry(nil), d.sshConfigEntries...)
	loading := d.sshConfigLoading
	d.mu.Unlock()
	if loading && len(entries) == 0 {
		ui.Text(c, msg(c, "settings.ssh.configLoading", nil)).FontSize(12).TextColor(c.Theme().TextMuted)
		return
	}
	if len(entries) == 0 {
		return
	}
	items := make([]clientui.SettingsSelectItem, 0, len(entries))
	for _, e := range entries {
		items = append(items, clientui.SettingsSelectItem{Value: e.Alias, Label: e.Alias})
	}
	d.mu.Lock()
	sel := d.sshConfigSelected
	d.mu.Unlock()
	ph := msg(c, "settings.ssh.configPlaceholder", nil)
	value := sel
	if value == "" {
		value = ph
	}
	cfgLabel := msg(c, "settings.ssh.configLabel", nil)
	clientui.SettingsField(c, cfgLabel, func() {
		clientui.SettingsSelect(c, "ssh-config-select", &d.sshConfigOpen, 0, value, items, func(choice string) {
			if choice != "" && choice != ph {
				d.applySSHConfigSelection(choice)
			}
		})
	})
	if d.sshForm.ProxyJump != "" {
		j := strings.ReplaceAll(strings.ReplaceAll(d.sshForm.ProxyJump, "\n", " "), "\r", " ")
		ui.Text(c, msg(c, "settings.ssh.proxyJumpInfo", map[string]any{"jump": j})).
			FillWidth().FontSize(12).TextColor(c.Theme().TextMuted)
	}
	if d.sshForm.ProxyCommand != "" {
		cmd := strings.ReplaceAll(strings.ReplaceAll(d.sshForm.ProxyCommand, "\n", " "), "\r", " ")
		runes := []rune(cmd)
		if len(runes) > 120 {
			cmd = string(runes[:120]) + "…"
		}
		ui.Text(c, msg(c, "settings.ssh.proxyCommandWarn", map[string]any{"cmd": cmd})).
			FillWidth().FontSize(12).TextColor(c.Theme().Warning).Role(ui.RoleAlert)
	}
}

func (d *Desktop) renderSSHFormDesktop(c *ui.Context, formErr error, keyBusy bool) {
	t := c.Theme()
	ui.Text(c, msg(c, "settings.ssh.hint", nil)).FillWidth().FontSize(13).TextColor(t.TextMuted).LineHeight(1.5)

	rowInput := func(key string, ptr *string, label, placeholder string, password bool) {
		l := label
		clientui.SettingsField(c, l, func() {
			el := ui.TextInput(c.Key(key), ptr).Label(l).Placeholder(placeholder).FillWidth().Disabled(keyBusy)
			if password {
				el.Password()
			}
			if focusKeyFromErr(formErr) == key {
				el.AutoFocus()
			}
		})
	}
	d.renderSSHConfigSelectDesktop(c)

	rowInput("ssh-host", &d.sshForm.Host, msg(c, "settings.ssh.host", nil), msg(c, "settings.ssh.hostExample", nil), false)
	rowInput("ssh-port", &d.sshForm.Port, msg(c, "settings.ssh.sshPort", nil), "22", false)
	rowInput("ssh-user", &d.sshForm.User, msg(c, "settings.ssh.user", nil), msg(c, "settings.ssh.userExample", nil), false)
	rowInput("ssh-server-port", &d.sshForm.ServerPort, msg(c, "settings.ssh.serverPort", nil), "4096", false)

	ui.Row(c).Gap(clientui.Space8).Children(func() {
		pwLabel := msg(c, "settings.ssh.authPassword", nil)
		if d.sshForm.AuthMode != clientcore.SSHAuthKey {
			if ui.PrimaryButton(c.Key("ssh-auth-password"), pwLabel).Clicked() {
				d.sshForm.AuthMode = clientcore.SSHAuthPassword
			}
		} else if ui.Button(c.Key("ssh-auth-password"), pwLabel).Clicked() {
			d.sshForm.AuthMode = clientcore.SSHAuthPassword
		}
		keyLabel := msg(c, "settings.ssh.authKey", nil)
		if d.sshForm.AuthMode == clientcore.SSHAuthKey {
			if ui.PrimaryButton(c.Key("ssh-auth-key"), keyLabel).Clicked() {
				d.sshForm.AuthMode = clientcore.SSHAuthKey
			}
		} else if ui.Button(c.Key("ssh-auth-key"), keyLabel).Clicked() {
			d.sshForm.AuthMode = clientcore.SSHAuthKey
		}
	})

	if d.sshForm.AuthMode == clientcore.SSHAuthKey {
		ui.Row(c).Gap(clientui.Space8).AlignItems(ui.Center).Children(func() {
			if ui.Button(c.Key("ssh-pick-key"), msg(c, "settings.ssh.pickKey", nil)).Disabled(keyBusy).Clicked() {
				d.pickSSHPrivateKey()
			}
			label := msg(c, "settings.ssh.keyNone", nil)
			if d.sshForm.KeyFileName != "" {
				label = msg(c, "settings.ssh.keyChosen", map[string]any{"name": d.sshForm.KeyFileName})
			} else if d.sshForm.PrivateKeyPEM != "" {
				label = msg(c, "settings.ssh.keyChosen", map[string]any{"name": "PEM"})
			}
			ui.Text(c, label).Grow(1).FontSize(12).TextColor(t.TextMuted).SingleLine().TruncateMiddle()
		})
		ui.TextArea(c.Key("ssh-key-pem"), &d.sshForm.PrivateKeyPEM).Label(msg(c, "settings.ssh.keyPasteLabel", nil)).
			Height(96).FillWidth()
		rowInput("ssh-passphrase", &d.sshForm.Passphrase, msg(c, "settings.ssh.passphrase", nil), "", true)
	} else {
		rowInput("ssh-password", &d.sshForm.Password, msg(c, "settings.ssh.password", nil), "", true)
	}

	advLabel := msg(c, "settings.ssh.advanced", nil)
	advBtn := ui.ButtonBase(c.Key("ssh-advanced")).Height(28).Label(advLabel).AlignItems(ui.Center).Gap(clientui.Space8)
	advBtn.Children(func() { ui.Text(c, advLabel).FontSize(13).TextColor(t.TextMuted) })
	if advBtn.Clicked() {
		d.sshForm.AdvancedOpen = !d.sshForm.AdvancedOpen
	}
	if d.sshForm.AdvancedOpen {
		rowInput("ssh-external-host", &d.sshForm.ExternalHost, msg(c, "settings.ssh.externalHost", nil), "", false)
		rowInput("ssh-external-port", &d.sshForm.ExternalPort, msg(c, "settings.ssh.externalPort", nil), "", false)
		ui.Text(c, msg(c, "settings.ssh.natHint", nil)).FillWidth().FontSize(12).TextColor(t.TextMuted)
		rowInput("ssh-mirror-url", &d.sshForm.MirrorURL, msg(c, "settings.ssh.mirrorURL", nil), msg(c, "settings.ssh.mirrorExample", nil), false)
		ui.Text(c, msg(c, "settings.ssh.mirrorHint", nil)).FillWidth().FontSize(12).TextColor(t.TextMuted)
	}
	if formErr != nil {
		var se *clientcore.SSHError
		if errors.As(formErr, &se) {
			settingsError(c, clientui.SSHErrorText(c, se.Kind, se.Detail))
		} else {
			settingsError(c, formErr.Error())
		}
	}
	ui.Row(c).Gap(clientui.Space8).Justify(ui.End).Children(func() {
		if ui.Button(c.Key("ssh-cancel"), msg(c, "common.cancel", nil)).Clicked() {
			d.cancelSSHTaskAndClose()
		}
		if ui.PrimaryButton(c.Key("ssh-submit"), msg(c, "settings.ssh.start", nil)).
			Disabled(!d.sshForm.Complete() || keyBusy || d.sshForm.ProxyCommand != "").Clicked() {
			d.startSSHTask()
		}
	})
}

func focusKeyFromErr(err error) string {
	var se *clientcore.SSHError
	if !errors.As(err, &se) {
		return ""
	}
	switch se.Detail {
	case "port":
		return "ssh-port"
	case "server_port":
		return "ssh-server-port"
	case "external_port":
		return "ssh-external-port"
	case "external_host":
		return "ssh-external-host"
	case "password":
		return "ssh-password"
	case "private_key":
		return "ssh-key-pem"
	case "mirror_url":
		return "ssh-mirror-url"
	default:
		return "ssh-host"
	}
}

func (d *Desktop) renderSSHWorkingDesktop(c *ui.Context, snap clientcore.SSHSnapshot) {
	t := c.Theme()
	stageText := clientui.SSHStageLabel(c, snap.Stage)
	ui.Text(c, stageText).FontSize(14).Role(ui.RoleStatus).Label(stageText)
	ui.Text(c, msg(c, "settings.ssh.workingHint", nil)).FillWidth().FontSize(13).TextColor(t.TextMuted)
	if snap.Stage == clientcore.SSHStageDownloading || snap.Stage == clientcore.SSHStageUploading {
		if snap.TotalBytes > 0 || snap.ReceivedBytes > 0 {
			ui.Text(c, clientui.SSHProgressText(c, snap.ReceivedBytes, snap.TotalBytes)).FontSize(12).TextColor(t.TextMuted)
		}
	}
	ui.Row(c).Gap(clientui.Space8).Justify(ui.End).Children(func() {
		if ui.Button(c.Key("ssh-cancel-run"), msg(c, "settings.ssh.cancelRun", nil)).Clicked() {
			d.cancelSSHTaskAndClose()
		}
	})
}

func (d *Desktop) renderSSHHostKeyDesktop(c *ui.Context, task clientui.SSHTaskRunner, snap clientcore.SSHSnapshot) {
	t := c.Theme()
	p := snap.HostKey
	ui.Text(c, msg(c, "settings.ssh.hostKeyTitle", nil)).FontSize(15).Bold()
	ui.Text(c, msg(c, "settings.ssh.hostKeyFirstHint", map[string]any{"host": p.Address})).
		FillWidth().FontSize(13).TextColor(t.TextMuted).LineHeight(1.5)
	ui.Text(c, p.KeyType).FontSize(12).TextColor(t.TextMuted)
	fp := ui.Text(c, p.Fingerprint).FillWidth().FontSize(12)
	clientui.Tooltip(c, fp, p.Fingerprint)
	ui.Row(c).Gap(clientui.Space8).Justify(ui.End).Children(func() {
		if ui.Button(c.Key("ssh-copy-fp"), msg(c, "settings.ssh.copyFingerprint", nil)).Clicked() {
			c.WriteClipboard(p.Fingerprint)
		}
		if ui.Button(c.Key("ssh-hk-cancel"), msg(c, "common.cancel", nil)).Clicked() {
			d.cancelSSHTaskAndClose()
		}
		if ui.PrimaryButton(c.Key("ssh-hk-trust"), msg(c, "settings.ssh.trustHost", nil)).Clicked() {
			task.RespondHostKey(snap.PromptID, true)
		}
	})
}

func (d *Desktop) renderSSHOverwriteDesktop(c *ui.Context, task clientui.SSHTaskRunner, snap clientcore.SSHSnapshot) {
	t := c.Theme()
	p := snap.Overwrite
	state := msg(c, "settings.ssh.stoppedState", nil)
	if p.Running {
		state = msg(c, "settings.ssh.runningState", nil)
	}
	version := p.InstalledVersion
	if version == "" {
		version = "?"
	}
	ui.Text(c, msg(c, "settings.ssh.overwriteTitle", nil)).FontSize(15).Bold()
	ui.Text(c, msg(c, "settings.ssh.overwriteBody", map[string]any{
		"version": version, "path": p.BinPath, "state": state,
	})).FillWidth().FontSize(13).TextColor(t.TextMuted).LineHeight(1.5)
	ui.Row(c).Gap(clientui.Space8).Justify(ui.End).Children(func() {
		if ui.Button(c.Key("ssh-ow-cancel"), msg(c, "common.cancel", nil)).Clicked() {
			d.cancelSSHTaskAndClose()
		}
		if ui.Button(c.Key("ssh-overwrite"), msg(c, "settings.ssh.overwriteYes", nil)).Clicked() {
			task.RespondOverwrite(snap.PromptID, clientcore.OverwriteReplace)
		}
		// Safe non-destructive choice is primary and default-focused (PERM-02).
		if ui.PrimaryButton(c.Key("ssh-keep"), msg(c, "settings.ssh.overwriteNo", nil)).AutoFocus().Clicked() {
			task.RespondOverwrite(snap.PromptID, clientcore.OverwriteKeep)
		}
	})
}

func (d *Desktop) renderSSHKeyboardDesktop(c *ui.Context, task clientui.SSHTaskRunner, snap clientcore.SSHSnapshot) {
	t := c.Theme()
	p := snap.Keyboard
	ui.Text(c, msg(c, "settings.ssh.keyboardTitle", nil)).FontSize(15).Bold()
	if p.Instruction != "" {
		ui.Text(c, p.Instruction).FillWidth().FontSize(13).TextColor(t.TextMuted)
	}
	d.mu.Lock()
	if d.sshKeyboardID != snap.PromptID || len(d.sshKeyboardVals) != len(p.Questions) {
		d.sshKeyboardID = snap.PromptID
		d.sshKeyboardVals = make([]string, len(p.Questions))
	}
	vals := d.sshKeyboardVals
	d.mu.Unlock()
	for i, q := range p.Questions {
		in := ui.TextInput(c.Key("ssh-kb-"+strconv.Itoa(i)), &vals[i]).Label(q.Prompt).FillWidth()
		if !q.Echo {
			in.Password()
		}
	}
	ui.Row(c).Gap(clientui.Space8).Justify(ui.End).Children(func() {
		if ui.Button(c.Key("ssh-kb-cancel"), msg(c, "common.cancel", nil)).Clicked() {
			d.cancelSSHTaskAndClose()
		}
		if ui.PrimaryButton(c.Key("ssh-kb-submit"), msg(c, "settings.ssh.submitAnswers", nil)).Clicked() {
			task.RespondKeyboard(snap.PromptID, vals)
		}
	})
}

func (d *Desktop) renderSSHRelayDesktop(c *ui.Context, task clientui.SSHTaskRunner, snap clientcore.SSHSnapshot) {
	t := c.Theme()
	p := snap.Relay
	d.mu.Lock()
	promptMark := p.DirectURL + "#" + strconv.FormatUint(snap.PromptID, 10)
	if d.sshRelayFor != promptMark {
		d.sshRelayFor = promptMark
		u := p.SuggestedRelayURL
		if u == "" {
			u = p.ExistingRelayURL
		}
		d.sshRelayURL = u
		d.sshRelayKey = ""
		d.sshRememberRelayKey = true
	}
	errKind, errDetail := snap.ErrorKind, snap.ErrorDetail
	d.mu.Unlock()
	ui.Text(c, msg(c, "settings.ssh.relayTitle", nil)).FontSize(15).Bold()
	ui.Text(c, msg(c, "settings.ssh.relayBody", map[string]any{"endpoint": p.DirectURL})).
		FillWidth().FontSize(13).TextColor(t.TextMuted).LineHeight(1.5)
	urlLabel := msg(c, "settings.ssh.relayURL", nil)
	clientui.SettingsField(c, urlLabel, func() {
		ui.TextInput(c.Key("ssh-relay-url"), &d.sshRelayURL).Label(urlLabel).
			Placeholder(msg(c, "settings.ssh.relayURLExample", nil)).FillWidth()
	})
	keyLabel := msg(c, "settings.ssh.relayKey", nil)
	clientui.SettingsField(c, keyLabel, func() {
		ui.TextInput(c.Key("ssh-relay-key"), &d.sshRelayKey).Label(keyLabel).Password().FillWidth()
	})
	ui.Text(c, msg(c, "settings.ssh.relayHint", nil)).FillWidth().FontSize(12).TextColor(t.TextMuted)
	ui.Checkbox(c.Key("ssh-relay-remember"), &d.sshRememberRelayKey, msg(c, "settings.ssh.rememberRelayKey", nil)).MinHeight(clientui.Space24)
	if errKind != "" {
		settingsError(c, clientui.SSHErrorText(c, errKind, errDetail))
	}
	ui.Row(c).Gap(clientui.Space8).Justify(ui.End).Children(func() {
		if ui.Button(c.Key("ssh-relay-cancel"), msg(c, "common.cancel", nil)).Clicked() {
			d.cancelSSHTaskAndClose()
		}
		if ui.Button(c.Key("ssh-retry-direct"), msg(c, "settings.ssh.retryDirect", nil)).Clicked() {
			task.RespondRelay(snap.PromptID, clientcore.SSHRelayDecision{Action: clientcore.SSHRelayRetryDirect})
		}
		if ui.PrimaryButton(c.Key("ssh-relay-submit"), msg(c, "settings.ssh.useRelay", nil)).
			Disabled(d.sshRelayURL == "").Clicked() {
			task.RespondRelay(snap.PromptID, clientcore.SSHRelayDecision{
				Action: clientcore.SSHRelayUseRelay, RelayURL: d.sshRelayURL, EnrollKey: d.sshRelayKey,
				RememberKey: d.sshRememberRelayKey,
			})
		}
	})
}
