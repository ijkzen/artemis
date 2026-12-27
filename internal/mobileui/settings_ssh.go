package mobileui

import (
	"context"
	"errors"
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

// openSSHTaskSheet opens the SSH bootstrap sheet from the Servers card menu.
// Called inside a build callback: only mutates UI-thread fields.
func (m *Mobile) openSSHTaskSheet() {
	m.mu.Lock()
	if m.sshTask != nil {
		m.mu.Unlock()
		return
	}
	if m.sshForm.Port == "" {
		// Phone OS account names ("u0_a…", "root") are not SSH login names.
		d := clientui.NewSSHFormDraft("")
		d.Port = "22"
		m.sshForm = d
	}
	m.sshFormErr = nil
	m.sshRunErr = nil
	m.sshOpen = true
	m.mu.Unlock()
}

func (m *Mobile) closeSSHTaskSheet() {
	m.mu.Lock()
	task := m.sshTask
	m.sshTask = nil
	m.sshOpen = false
	m.sshSeq++
	m.sshKeySeq++
	m.sshKeyBusy = false
	m.sshFormErr = nil
	m.sshRunErr = nil
	m.sshRelayURL = ""
	m.sshRelayKey = ""
	m.sshForm.ClearSecrets()
	m.mu.Unlock()
	if task != nil {
		task.Cancel()
	}
}

func (m *Mobile) backToSSHForm() {
	m.mu.Lock()
	task := m.sshTask
	m.sshTask = nil
	m.sshRunErr = nil
	m.sshFormErr = nil
	m.mu.Unlock()
	if task != nil {
		task.Cancel()
	}
}

func (m *Mobile) startSSHTask() {
	prevCore, _, _ := m.activeServer()
	m.mu.Lock()
	if m.sshTask != nil || !m.sshOpen {
		m.mu.Unlock()
		return
	}
	formCopy := m.sshForm
	spec, err := formCopy.Spec()
	if err != nil {
		m.sshFormErr = err
		m.mu.Unlock()
		return
	}
	factory := m.sshTaskFactory
	if factory == nil {
		factory = func(opts clientcore.SSHTaskOptions, s clientcore.SSHConnectSpec) (clientui.SSHTaskRunner, error) {
			return clientcore.NewSSHTask(opts, s)
		}
	}
	store := m.secrets()
	runner, err := factory(clientcore.SSHTaskOptions{
		KnownHosts: m.sshKnownHosts,
		ClientKind: clientkit.KindMobile,
		OnChange:   func() { m.onMain(func() {}) },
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
		m.sshFormErr = err
		m.mu.Unlock()
		return
	}
	m.sshTask = runner
	m.sshSyncPrevCore = prevCore
	m.sshFormErr = nil
	m.sshRunErr = nil
	m.sshSeq++
	seq := m.sshSeq
	m.mu.Unlock()
	go m.runSSHTask(runner, seq)
}

func (m *Mobile) runSSHTask(runner clientui.SSHTaskRunner, seq uint64) {
	res, err := runner.Run(context.Background())
	if err == nil && res != nil {
		m.mu.Lock()
		storeFn := m.sshStorePaired
		m.mu.Unlock()
		var serverID string
		var addErr error
		if storeFn != nil {
			serverID, addErr = storeFn(res)
		} else {
			serverID, addErr = m.AddServer(mobileAddSpec{
				Name: res.Name, Endpoint: res.Endpoint, Pin: res.Pin, Token: res.Token,
				DeviceID: res.DeviceID, Link: res.Link, RelayID: res.RelayID, RelayTicket: res.RelayTicket,
			})
		}
		if addErr != nil {
			err = addErr
		} else {
			m.onMain(func() {
				m.mu.Lock()
				current := m.sshTask == runner && m.sshSeq == seq
				if current {
					m.sshTask = nil
					m.sshOpen = false
					m.sshFormErr = nil
					m.sshRunErr = nil
					m.sshRelayURL = ""
					m.sshRelayKey = ""
					m.sshForm.ClearSecrets()
					m.sshPendingSelectID = serverID
				}
				m.mu.Unlock()
				if current {
					m.openSSHProviderSyncPrompt(serverID)
				}
			})
			return
		}
	}
	m.mu.Lock()
	if m.sshTask == runner && m.sshSeq == seq {
		m.sshRunErr = err
	}
	m.mu.Unlock()
	m.onMain(func() {})
}

func (m *Mobile) pickSSHPrivateKeyMobile() {
	m.mu.Lock()
	if m.sshKeyBusy || m.sshTask != nil {
		m.mu.Unlock()
		return
	}
	m.sshKeySeq++
	seq := m.sshKeySeq
	m.sshKeyBusy = true
	m.sshFormErr = nil
	openFn := m.openFileDialog
	if openFn == nil {
		openFn = mygo.Dialog.Open
	}
	m.mu.Unlock()

	opts := mygo.OpenDialogOptions{
		Title:           msgNow("settings.ssh.keyLabel", nil),
		ButtonLabel:     msgNow("settings.ssh.pickKey", nil),
		ShowHiddenFiles: true,
	}
	go func() {
		paths, err := openFn(opts)
		if err != nil || len(paths) == 0 {
			m.onMain(func() {
				m.mu.Lock()
				if m.sshKeySeq == seq {
					m.sshKeyBusy = false
				}
				m.mu.Unlock()
			})
			return
		}
		chosen := paths[0]
		pem, readErr := clientui.ReadSSHPrivateKeyFile(chosen, runtime.GOOS == "android" || runtime.GOOS == "ios")
		m.onMain(func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			if m.sshKeySeq != seq || !m.sshOpen {
				return
			}
			m.sshKeyBusy = false
			if readErr != nil {
				m.sshFormErr = &clientcore.SSHError{Kind: clientcore.SSHErrInvalidSpec, Detail: "private_key"}
				return
			}
			m.sshForm.PrivateKeyPEM = pem
			m.sshForm.KeyFileName = filepath.Base(chosen)
			m.sshFormErr = nil
		})
	}()
}

func (m *Mobile) sshServerSheet(c *ui.Context) {
	m.mu.Lock()
	wasOpen := m.sshOpen
	task := m.sshTask
	formErr := m.sshFormErr
	runErr := m.sshRunErr
	keyBusy := m.sshKeyBusy
	m.mu.Unlock()
	if !wasOpen {
		return
	}
	title := msg(c, "settings.ssh.title", nil)
	// Pass the stable field pointer: MobileSheet keys its state by *bool.
	openTarget := &m.sshOpen
	clientui.MobileSheet(c, openTarget, clientui.MobileSheetOptions{
		Detents: []float32{0.92},
		Label:   title,
	}, func() {
		ui.Column(c).FillWidth().Children(func() {
			ui.Row(c).Height(48).FillWidth().Padding(0, 16).AlignItems(ui.Center).Children(func() {
				ui.Text(c, title).FontSize(20 * clientui.TextScale(c)).FontWeight(600).Role(ui.RoleHeading).Level(2)
			})
			ui.Scroll(c.Key("ssh-sheet-scroll")).Grow(1).FillWidth().Children(func() {
				ui.Column(c).Padding(4, 16, 24, 16).Gap(12).FillWidth().Children(func() {
					switch task {
					case nil:
						m.renderSSHFormMobile(c, formErr, keyBusy)
					default:
						snap := task.Snapshot()
						switch {
						case snap.WaitingFor == clientcore.SSHPromptHostKey && snap.HostKey != nil:
							m.renderSSHHostKeyMobile(c, task, snap)
						case snap.WaitingFor == clientcore.SSHPromptOverwrite && snap.Overwrite != nil:
							m.renderSSHOverwriteMobile(c, task, snap)
						case snap.WaitingFor == clientcore.SSHPromptKeyboard && snap.Keyboard != nil:
							m.renderSSHKeyboardMobile(c, task, snap)
						case snap.WaitingFor == clientcore.SSHPromptRelay && snap.Relay != nil:
							m.renderSSHRelayMobile(c, task, snap)
						case snap.Stage == clientcore.SSHStageFailed || runErr != nil:
							m.renderSSHFailedMobile(c, snap, runErr)
						default:
							m.renderSSHWorkingMobile(c, snap)
						}
					}
				})
			})
		})
	})
	if !*openTarget {
		m.closeSSHTaskSheet()
	}
}

func (m *Mobile) sshFieldMobile(c *ui.Context, key, label, placeholder string, ptr *string, password bool) {
	clientui.SettingsField(c, label, func() {
		el := settingsInput(c, key, ptr, label, placeholder).FillWidth()
		if password {
			el.Password()
		}
		el.Disabled(false)
	})
}

func (m *Mobile) renderSSHFormMobile(c *ui.Context, formErr error, keyBusy bool) {
	t := c.Theme()
	ui.Text(c, msg(c, "settings.ssh.hint", nil)).FillWidth().FontSize(14 * clientui.TextScale(c)).
		TextColor(t.TextMuted).LineHeight(1.45)
	m.sshFieldMobile(c, "ssh-host", msg(c, "settings.ssh.host", nil), msg(c, "settings.ssh.hostExample", nil), &m.sshForm.Host, false)
	m.sshFieldMobile(c, "ssh-port", msg(c, "settings.ssh.sshPort", nil), "22", &m.sshForm.Port, false)
	m.sshFieldMobile(c, "ssh-user", msg(c, "settings.ssh.user", nil), msg(c, "settings.ssh.userExample", nil), &m.sshForm.User, false)
	m.sshFieldMobile(c, "ssh-server-port", msg(c, "settings.ssh.serverPort", nil), "4096", &m.sshForm.ServerPort, false)

	ui.Row(c).FillWidth().Gap(clientui.Space8).Children(func() {
		pwLabel := msg(c, "settings.ssh.authPassword", nil)
		pwOpts := clientui.TouchButtonOptions{Key: "ssh-auth-password", Label: pwLabel, Primary: m.sshForm.AuthMode != clientcore.SSHAuthKey}
		pw := clientui.TouchButton(c, pwOpts).Grow(1)
		if pw.Clicked() {
			m.sshForm.AuthMode = clientcore.SSHAuthPassword
		}
		keyLabel := msg(c, "settings.ssh.authKey", nil)
		keyOpts := clientui.TouchButtonOptions{Key: "ssh-auth-key", Label: keyLabel, Primary: m.sshForm.AuthMode == clientcore.SSHAuthKey}
		kb := clientui.TouchButton(c, keyOpts).Grow(1)
		if kb.Clicked() {
			m.sshForm.AuthMode = clientcore.SSHAuthKey
		}
	})

	if m.sshForm.AuthMode == clientcore.SSHAuthKey {
		pickLabel := msg(c, "settings.ssh.pickKey", nil)
		pick := clientui.TouchButton(c, clientui.TouchButtonOptions{Key: "ssh-pick-key", Label: pickLabel, Disabled: keyBusy}).FillWidth()
		if pick.Clicked() {
			m.pickSSHPrivateKeyMobile()
		}
		stateText := msg(c, "settings.ssh.keyNone", nil)
		if m.sshForm.KeyFileName != "" {
			stateText = msg(c, "settings.ssh.keyChosen", map[string]any{"name": m.sshForm.KeyFileName})
		}
		ui.Text(c, stateText).FillWidth().FontSize(12).TextColor(t.TextMuted).SingleLine()
		clientui.SettingsField(c, msg(c, "settings.ssh.keyPasteLabel", nil), func() {
			ui.TextArea(c.Key("ssh-key-pem"), &m.sshForm.PrivateKeyPEM).
				Label(msg(c, "settings.ssh.keyPasteLabel", nil)).FontSize(14 * clientui.TextScale(c)).
				Height(112).FillWidth()
		})
		m.sshFieldMobile(c, "ssh-passphrase", msg(c, "settings.ssh.passphrase", nil), "", &m.sshForm.Passphrase, true)
	} else {
		m.sshFieldMobile(c, "ssh-password", msg(c, "settings.ssh.password", nil), "", &m.sshForm.Password, true)
	}

	advLabel := msg(c, "settings.ssh.advanced", nil)
	adv := clientui.TouchButton(c, clientui.TouchButtonOptions{Key: "ssh-advanced", Label: advLabel}).FillWidth()
	if adv.Clicked() {
		m.sshForm.AdvancedOpen = !m.sshForm.AdvancedOpen
	}
	if m.sshForm.AdvancedOpen {
		m.sshFieldMobile(c, "ssh-external-host", msg(c, "settings.ssh.externalHost", nil), "", &m.sshForm.ExternalHost, false)
		m.sshFieldMobile(c, "ssh-external-port", msg(c, "settings.ssh.externalPort", nil), "", &m.sshForm.ExternalPort, false)
		ui.Text(c, msg(c, "settings.ssh.natHint", nil)).FillWidth().FontSize(12).TextColor(t.TextMuted)
		m.sshFieldMobile(c, "ssh-mirror-url", msg(c, "settings.ssh.mirrorURL", nil), "", &m.sshForm.MirrorURL, false)
		ui.Text(c, msg(c, "settings.ssh.mirrorHint", nil)).FillWidth().FontSize(12).TextColor(t.TextMuted)
	}
	m.renderSSHFormErrorMobile(c, formErr)
	m.sshButtonsMobile(c, "ssh-cancel", msg(c, "common.cancel", nil), false, m.closeSSHTaskSheet,
		"ssh-submit", msg(c, "settings.ssh.start", nil), !m.sshForm.Complete() || keyBusy, m.startSSHTask)
}

func (m *Mobile) renderSSHFormErrorMobile(c *ui.Context, formErr error) {
	if formErr == nil {
		return
	}
	text := formErr.Error()
	var se *clientcore.SSHError
	if errors.As(formErr, &se) {
		text = clientui.SSHErrorText(c, se.Kind, se.Detail)
	}
	ui.Text(c, text).FillWidth().FontSize(14).TextColor(c.Theme().Danger).Role(ui.RoleAlert).Label(text)
}

func (m *Mobile) sshButtonsMobile(c *ui.Context, cancelKey, cancelLabel string, cancelDisabled bool, onCancel func(),
	actionKey, actionLabel string, actionDisabled bool, onAction func()) {
	settingsButtons(c, settingsActions{
		cancelKey: cancelKey, cancelLabel: cancelLabel, cancelDisabled: cancelDisabled, onCancel: onCancel,
		actionKey: actionKey, actionLabel: actionLabel, actionDisabled: actionDisabled, onAction: onAction,
	})
}

func (m *Mobile) renderSSHWorkingMobile(c *ui.Context, snap clientcore.SSHSnapshot) {
	t := c.Theme()
	ui.Text(c, clientui.SSHStageLabel(c, snap.Stage)).FillWidth().FontSize(16).Role(ui.RoleStatus)
	ui.Text(c, msg(c, "settings.ssh.workingHint", nil)).FillWidth().FontSize(14).TextColor(t.TextMuted)
	if snap.TotalBytes > 0 || snap.ReceivedBytes > 0 {
		ui.Text(c, clientui.SSHProgressText(c, snap.ReceivedBytes, snap.TotalBytes)).FontSize(12).TextColor(t.TextMuted)
	}
	btn := clientui.TouchButton(c, clientui.TouchButtonOptions{Key: "ssh-cancel-run", Label: msg(c, "settings.ssh.cancelRun", nil)}).FillWidth()
	if btn.Clicked() {
		m.closeSSHTaskSheet()
	}
}

func (m *Mobile) renderSSHHostKeyMobile(c *ui.Context, task clientui.SSHTaskRunner, snap clientcore.SSHSnapshot) {
	t := c.Theme()
	p := snap.HostKey
	ui.Text(c, msg(c, "settings.ssh.hostKeyTitle", nil)).FontSize(16).Bold()
	ui.Text(c, msg(c, "settings.ssh.hostKeyFirstHint", map[string]any{"host": p.Address})).
		FillWidth().FontSize(14).TextColor(t.TextMuted).LineHeight(1.45)
	ui.Text(c, p.KeyType).FontSize(12).TextColor(t.TextMuted)
	ui.Text(c, p.Fingerprint).FillWidth().FontSize(12)
	btn := clientui.TouchButton(c, clientui.TouchButtonOptions{Key: "ssh-copy-fp", Label: msg(c, "settings.ssh.copyFingerprint", nil)}).FillWidth()
	if btn.Clicked() {
		c.WriteClipboard(p.Fingerprint)
	}
	m.sshButtonsMobile(c, "ssh-hk-cancel", msg(c, "common.cancel", nil), false, m.closeSSHTaskSheet,
		"ssh-hk-trust", msg(c, "settings.ssh.trustHost", nil), false, func() { task.RespondHostKey(snap.PromptID, true) })
}

func (m *Mobile) renderSSHOverwriteMobile(c *ui.Context, task clientui.SSHTaskRunner, snap clientcore.SSHSnapshot) {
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
	ui.Text(c, msg(c, "settings.ssh.overwriteTitle", nil)).FontSize(16).Bold()
	ui.Text(c, msg(c, "settings.ssh.overwriteBody", map[string]any{
		"version": version, "path": p.BinPath, "state": state,
	})).FillWidth().FontSize(14).TextColor(t.TextMuted).LineHeight(1.45)
	ui.Column(c).FillWidth().Gap(clientui.Space8).Children(func() {
		ow := clientui.TouchButton(c, clientui.TouchButtonOptions{Key: "ssh-overwrite", Label: msg(c, "settings.ssh.overwriteYes", nil)}).FillWidth()
		if ow.Clicked() {
			task.RespondOverwrite(snap.PromptID, clientcore.OverwriteReplace)
		}
		keep := clientui.TouchButton(c, clientui.TouchButtonOptions{Key: "ssh-keep", Label: msg(c, "settings.ssh.overwriteNo", nil), Primary: true}).FillWidth()
		if keep.Clicked() {
			task.RespondOverwrite(snap.PromptID, clientcore.OverwriteKeep)
		}
		canc := clientui.TouchButton(c, clientui.TouchButtonOptions{Key: "ssh-ow-cancel", Label: msg(c, "common.cancel", nil)}).FillWidth()
		if canc.Clicked() {
			m.closeSSHTaskSheet()
		}
	})
}

func (m *Mobile) renderSSHKeyboardMobile(c *ui.Context, task clientui.SSHTaskRunner, snap clientcore.SSHSnapshot) {
	t := c.Theme()
	p := snap.Keyboard
	ui.Text(c, msg(c, "settings.ssh.keyboardTitle", nil)).FontSize(16).Bold()
	if p.Instruction != "" {
		ui.Text(c, p.Instruction).FillWidth().FontSize(14).TextColor(t.TextMuted)
	}
	m.mu.Lock()
	if m.sshKeyboardID != snap.PromptID || len(m.sshKeyboardVals) != len(p.Questions) {
		m.sshKeyboardID = snap.PromptID
		m.sshKeyboardVals = make([]string, len(p.Questions))
	}
	vals := m.sshKeyboardVals
	m.mu.Unlock()
	for i, q := range p.Questions {
		in := settingsInput(c, "ssh-kb-"+strconv.Itoa(i), &vals[i], q.Prompt, "").FillWidth()
		if !q.Echo {
			in.Password()
		}
	}
	m.sshButtonsMobile(c, "ssh-kb-cancel", msg(c, "common.cancel", nil), false, m.closeSSHTaskSheet,
		"ssh-kb-submit", msg(c, "settings.ssh.submitAnswers", nil), false, func() { task.RespondKeyboard(snap.PromptID, vals) })
}

func (m *Mobile) renderSSHFailedMobile(c *ui.Context, snap clientcore.SSHSnapshot, runErr error) {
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
	ui.Text(c, errText).FillWidth().FontSize(16).TextColor(c.Theme().Danger).Role(ui.RoleAlert).Label(errText)
	m.sshButtonsMobile(c, "ssh-close-failed", msg(c, "common.close", nil), false, m.closeSSHTaskSheet,
		"ssh-back-form", msg(c, "settings.ssh.back", nil), false, m.backToSSHForm)
}

func (m *Mobile) renderSSHRelayMobile(c *ui.Context, task clientui.SSHTaskRunner, snap clientcore.SSHSnapshot) {
	t := c.Theme()
	p := snap.Relay
	m.mu.Lock()
	promptMark := p.DirectURL + "#" + strconv.FormatUint(snap.PromptID, 10)
	if m.sshRelayFor != promptMark {
		m.sshRelayFor = promptMark
		u := p.SuggestedRelayURL
		if u == "" {
			u = p.ExistingRelayURL
		}
		m.sshRelayURL = u
		m.sshRelayKey = ""
		m.sshRememberRelayKey = true
	}
	errKind, errDetail := snap.ErrorKind, snap.ErrorDetail
	m.mu.Unlock()
	ui.Text(c, msg(c, "settings.ssh.relayTitle", nil)).FontSize(16).Bold()
	ui.Text(c, msg(c, "settings.ssh.relayBody", map[string]any{"endpoint": p.DirectURL})).
		FillWidth().FontSize(14).TextColor(t.TextMuted).LineHeight(1.45)
	m.sshFieldMobile(c, "ssh-relay-url", msg(c, "settings.ssh.relayURL", nil),
		msg(c, "settings.ssh.relayURLExample", nil), &m.sshRelayURL, false)
	m.sshFieldMobile(c, "ssh-relay-key", msg(c, "settings.ssh.relayKey", nil), "", &m.sshRelayKey, true)
	ui.Checkbox(c.Key("ssh-relay-remember"), &m.sshRememberRelayKey, msg(c, "settings.ssh.rememberRelayKey", nil)).MinHeight(44)
	ui.Text(c, msg(c, "settings.ssh.relayHint", nil)).FillWidth().FontSize(12).TextColor(t.TextMuted)
	if errKind != "" {
		ui.Text(c, clientui.SSHErrorText(c, errKind, errDetail)).FillWidth().FontSize(14).
			TextColor(t.Danger).Role(ui.RoleAlert)
	}
	ui.Column(c).FillWidth().Gap(clientui.Space8).Children(func() {
		submit := clientui.TouchButton(c, clientui.TouchButtonOptions{
			Key: "ssh-relay-submit", Label: msg(c, "settings.ssh.useRelay", nil),
			Primary: true, Disabled: m.sshRelayURL == "",
		}).FillWidth()
		if submit.Clicked() {
			task.RespondRelay(snap.PromptID, clientcore.SSHRelayDecision{
				Action: clientcore.SSHRelayUseRelay, RelayURL: m.sshRelayURL, EnrollKey: m.sshRelayKey,
				RememberKey: m.sshRememberRelayKey,
			})
		}
		retry := clientui.TouchButton(c, clientui.TouchButtonOptions{Key: "ssh-retry-direct", Label: msg(c, "settings.ssh.retryDirect", nil)}).FillWidth()
		if retry.Clicked() {
			task.RespondRelay(snap.PromptID, clientcore.SSHRelayDecision{Action: clientcore.SSHRelayRetryDirect})
		}
		canc := clientui.TouchButton(c, clientui.TouchButtonOptions{Key: "ssh-relay-cancel", Label: msg(c, "common.cancel", nil)}).FillWidth()
		if canc.Clicked() {
			m.closeSSHTaskSheet()
		}
	})
}

func (m *Mobile) flushSSHPendingNav() {
	m.mu.Lock()
	sshSelect := m.sshPendingSelectID
	m.sshPendingSelectID = ""
	m.mu.Unlock()
	if sshSelect == "" {
		return
	}
	m.setTab(0)
	m.selectServer(sshSelect)
	m.ensureRouter()
	for m.settingsRouter.CanGoBack() {
		m.settingsRouter.Back()
	}
	m.settingsRouter.Replace(settingsRootPath)
	m.syncSettingsRouter()
}
