package clientcore

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/update"
	"github.com/ijkzen/artemis/protocol"
	"golang.org/x/crypto/ssh"
)

// SSHTaskOptions injects platform/storage dependencies into an SSH bootstrap
// task. Shells construct it once; tests override source and runner seams.
type SSHTaskOptions struct {
	KnownHosts         *SSHKnownHosts
	UpdateSource       *update.Source
	CacheDir           string
	ClientKind         string // clientkit.KindDesktop or KindMobile
	Hooks              SSHRunHooks
	OnChange           func()
	RelayHTTPClient    *http.Client
	DirectProbeTimeout time.Duration

	// ScriptRunner overrides remote embedded-script execution for tests. Nil
	// runs the embedded script over real SSH exec. The OS/arch gate lives in
	// that default path and is never bypassed in production shells.
	ScriptRunner func(ctx context.Context, client *ssh.Client, args ...string) (map[string]string, error)

	// PreferredRelayURL is the current active Server's configured relay URL,
	// offered first when direct pairing fails and relay pairing is needed.
	PreferredRelayURL string
	// ResolvePreferredRelayURL, when non-nil, runs on the worker to fetch the
	// current active Server's relay URL dynamically (avoids blocking UI thread).
	ResolvePreferredRelayURL func() string
	// LookupRelayEnrollKey, ForgetRelayEnrollKey and SaveRelayEnrollKey run on
	// the task worker goroutine (never the UI thread). Lookup/Save read and
	// write the client secret store for an enrollment key scoped by the
	// normalized relay URL. Nil disables silent reuse / persistence.
	LookupRelayEnrollKey func(normRelayURL string) (string, bool)
	ForgetRelayEnrollKey func(normRelayURL string)
	SaveRelayEnrollKey   func(normRelayURL, key string)

	// BootstrapEnv holds extra KEY=VALUE environment assignments placed in
	// front of the embedded script invocation. It exists for tests (the
	// script's ARTEMIS_BOOTSTRAP_TEST_HOOKS uname override); production shells
	// leave it nil so the remote host's real OS gate always applies.
	BootstrapEnv []string
}

type sshPromptAnswer struct {
	id      uint64
	kind    string
	trust   bool
	choice  OverwriteDecision
	answers []string
	relay   SSHRelayDecision
}

// SSHTask runs one cancellable SSH deployment and pairing. Call Run on a
// background worker goroutine and render Snapshot() on the UI thread.
type SSHTask struct {
	mu   sync.Mutex
	spec SSHConnectSpec
	opts SSHTaskOptions

	ctx    context.Context
	cancel context.CancelFunc

	stage     string
	waiting   string
	promptID  uint64
	answerCh  chan sshPromptAnswer
	hostKey   *HostKeyPromptInfo
	overwrite *OverwritePromptInfo
	keyboard  *SSHKeyboardPromptInfo
	relay     *SSHRelayPromptInfo
	received  int64
	total     int64
	errKind   SSHErrorKind
	errDetail string
	targetVer string
	directURL string

	secretVals      []string
	activeSSH       *sshConn
	currentMirror   string
	relayQuietTried bool
	relayReuseTried bool
}

func NewSSHTask(opts SSHTaskOptions, spec SSHConnectSpec) (*SSHTask, error) {
	norm, err := ValidateSSHSpec(spec)
	if err != nil {
		return nil, err
	}
	if opts.ClientKind == "" {
		opts.ClientKind = clientkit.KindDesktop
	}
	return &SSHTask{
		spec:     norm,
		opts:     opts,
		stage:    SSHStageConnecting,
		answerCh: make(chan sshPromptAnswer, 1),
	}, nil
}

func (t *SSHTask) Snapshot() SSHSnapshot {
	t.mu.Lock()
	defer t.mu.Unlock()
	s := SSHSnapshot{
		Stage:          t.stage,
		WaitingFor:     t.waiting,
		PromptID:       t.promptID,
		ReceivedBytes:  t.received,
		TotalBytes:     t.total,
		ErrorKind:      t.errKind,
		ErrorDetail:    t.errDetail,
		TargetVersion:  t.targetVer,
		DirectEndpoint: t.directURL,
	}
	if t.hostKey != nil {
		v := *t.hostKey
		s.HostKey = &v
	}
	if t.overwrite != nil {
		v := *t.overwrite
		s.Overwrite = &v
	}
	if t.keyboard != nil {
		v := *t.keyboard
		v.Questions = append([]SSHKeyboardQuestion(nil), t.keyboard.Questions...)
		s.Keyboard = &v
	}
	if t.relay != nil {
		v := *t.relay
		s.Relay = &v
	}
	return s
}

// Done is closed by Cancel so shells can observe cancellation if needed.
func (t *SSHTask) Cancel() {
	t.mu.Lock()
	cancel := t.cancel
	conn := t.activeSSH
	t.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if conn != nil {
		conn.Close()
	}
}

func (t *SSHTask) notify() {
	if t.opts.OnChange != nil {
		t.opts.OnChange()
	}
}

func (t *SSHTask) setStage(stage string) {
	t.mu.Lock()
	t.stage = stage
	t.mu.Unlock()
	t.notify()
}

func (t *SSHTask) setProgress(received, total int64) {
	t.mu.Lock()
	t.received = received
	if total > 0 {
		t.total = total
	}
	t.mu.Unlock()
	t.notify()
}

func (t *SSHTask) secretSnapshot() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]string(nil), t.secretVals...)
}

func (t *SSHTask) recordSecret(values ...string) {
	t.mu.Lock()
	t.addSecrets(values...)
	t.mu.Unlock()
}

func (t *SSHTask) setPromptLocked(kind string) {
	t.promptID++
	t.waiting = kind
	t.answerCh = make(chan sshPromptAnswer, 1)
}

func (t *SSHTask) clearPromptLocked() {
	t.waiting = ""
	t.hostKey = nil
	t.overwrite = nil
	t.keyboard = nil
	t.relay = nil
}

func (t *SSHTask) sendAnswer(a sshPromptAnswer) bool {
	t.mu.Lock()
	if t.waiting == "" || t.promptID != a.id || t.waiting != a.kind {
		t.mu.Unlock()
		return false
	}
	ch := t.answerCh
	t.mu.Unlock()
	select {
	case ch <- a:
		return true
	default:
		return false
	}
}

func (t *SSHTask) RespondHostKey(promptID uint64, trust bool) bool {
	return t.sendAnswer(sshPromptAnswer{id: promptID, kind: SSHPromptHostKey, trust: trust})
}

func (t *SSHTask) RespondOverwrite(promptID uint64, choice OverwriteDecision) bool {
	return t.sendAnswer(sshPromptAnswer{id: promptID, kind: SSHPromptOverwrite, choice: choice})
}

func (t *SSHTask) RespondKeyboard(promptID uint64, answers []string) bool {
	return t.sendAnswer(sshPromptAnswer{id: promptID, kind: SSHPromptKeyboard, answers: append([]string(nil), answers...)})
}

func (t *SSHTask) RespondRelay(promptID uint64, in SSHRelayDecision) bool {
	return t.sendAnswer(sshPromptAnswer{id: promptID, kind: SSHPromptRelay, relay: in})
}

func (t *SSHTask) waitPrompt(ctx context.Context, ch <-chan sshPromptAnswer, kind string) (sshPromptAnswer, error) {
	select {
	case a := <-ch:
		if a.kind != kind {
			return sshPromptAnswer{}, context.Canceled
		}
		return a, nil
	case <-ctx.Done():
		return sshPromptAnswer{}, ctx.Err()
	}
}

func (t *SSHTask) askHostKey(ctx context.Context, p HostKeyPromptInfo) (bool, error) {
	if t.opts.Hooks.HostKey != nil {
		return t.opts.Hooks.HostKey(ctx, p)
	}
	t.mu.Lock()
	t.setPromptLocked(SSHPromptHostKey)
	t.hostKey = &p
	ch := t.answerCh
	t.mu.Unlock()
	t.notify()
	a, err := t.waitPrompt(ctx, ch, SSHPromptHostKey)
	t.mu.Lock()
	t.clearPromptLocked()
	t.mu.Unlock()
	t.notify()
	return a.trust, err
}

func (t *SSHTask) askOverwrite(ctx context.Context, p OverwritePromptInfo) (OverwriteDecision, error) {
	if t.opts.Hooks.Overwrite != nil {
		return t.opts.Hooks.Overwrite(ctx, p)
	}
	t.mu.Lock()
	t.setPromptLocked(SSHPromptOverwrite)
	t.overwrite = &p
	ch := t.answerCh
	t.mu.Unlock()
	t.notify()
	a, err := t.waitPrompt(ctx, ch, SSHPromptOverwrite)
	t.mu.Lock()
	t.clearPromptLocked()
	t.mu.Unlock()
	t.notify()
	if err != nil {
		return OverwriteCancel, err
	}
	return a.choice, nil
}

func (t *SSHTask) askKeyboard(ctx context.Context, p SSHKeyboardPromptInfo) ([]string, error) {
	if t.opts.Hooks.KeyboardInteractive != nil {
		return t.opts.Hooks.KeyboardInteractive(ctx, p)
	}
	t.mu.Lock()
	t.setPromptLocked(SSHPromptKeyboard)
	t.keyboard = &p
	ch := t.answerCh
	t.mu.Unlock()
	t.notify()
	a, err := t.waitPrompt(ctx, ch, SSHPromptKeyboard)
	t.mu.Lock()
	t.clearPromptLocked()
	t.mu.Unlock()
	t.notify()
	return a.answers, err
}

func (t *SSHTask) askRelay(ctx context.Context, p SSHRelayPromptInfo) (SSHRelayDecision, error) {
	if t.opts.Hooks.Relay != nil {
		return t.opts.Hooks.Relay(ctx, p)
	}
	t.mu.Lock()
	t.setPromptLocked(SSHPromptRelay)
	t.relay = &p
	t.stage = SSHStageProbingDirect // visible banner alongside relay prompt
	ch := t.answerCh
	t.mu.Unlock()
	t.notify()
	a, err := t.waitPrompt(ctx, ch, SSHPromptRelay)
	t.mu.Lock()
	t.clearPromptLocked()
	t.mu.Unlock()
	t.notify()
	return a.relay, err
}

func (t *SSHTask) presentRelayError(kind SSHErrorKind, detail string) {
	t.mu.Lock()
	t.errKind = kind
	t.errDetail = redactSSHText(detail, t.secretVals)
	t.mu.Unlock()
	t.notify()
}

func (t *SSHTask) clearRelayError() {
	t.mu.Lock()
	t.errKind = ""
	t.errDetail = ""
	t.mu.Unlock()
}

type remoteProbeSummary struct {
	stateDir    string
	binPath     string
	pathBin     string
	binVersion  string
	arch        string
	running     bool
	existingPID int
	installed   bool
	xdgConfig   string
}

func (t *SSHTask) callScript(ctx context.Context, client *ssh.Client, args ...string) (map[string]string, error) {
	if t.opts.ScriptRunner != nil {
		return t.opts.ScriptRunner(ctx, client, args...)
	}
	res, err := t.runBootstrapScript(ctx, client, args...)
	return res.facts, err
}

// Run performs the SSH bootstrap and returns the paired server credentials
// once. The caller stores them via its existing AddServer method. Device
// tokens never enter Snapshot or logs.
func (t *SSHTask) Run(parent context.Context) (*SSHPairedServer, error) {
	ctx, cancel := context.WithCancel(parent)
	t.mu.Lock()
	t.ctx = ctx
	t.cancel = cancel
	t.mu.Unlock()
	defer func() {
		t.closeActiveSSH()
		cancel()
	}()

	res, err := t.run(ctx)
	if err == nil && ctx.Err() != nil {
		res = nil
		err = ctx.Err()
	}
	t.mu.Lock()
	if err != nil {
		var se *SSHError
		if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
			t.stage = SSHStageCanceled
			t.errKind = SSHErrCanceled
			t.errDetail = ""
		} else if errors.As(err, &se) {
			t.stage = SSHStageFailed
			t.errKind = se.Kind
			t.errDetail = redactSSHText(se.Detail, t.secretVals)
		} else {
			t.stage = SSHStageFailed
			t.errKind = SSHErrInternal
			t.errDetail = redactSSHText(err.Error(), t.secretVals)
		}
	} else {
		t.stage = SSHStageDone
		t.errKind = ""
		t.errDetail = ""
	}
	t.clearPromptLocked()
	t.mu.Unlock()
	t.notify()
	return res, err
}

func (t *SSHTask) run(ctx context.Context) (*SSHPairedServer, error) {
	t.setStage(SSHStageConnecting)
	if _, err := parseSSHSignerIfNeeded(t.spec); err != nil {
		return nil, err
	}
	conn, err := t.dialSSH(ctx, t.spec)
	if err != nil {
		return nil, err
	}
	defer conn.Close()

	// Idle keepalive while the user reads a fingerprint or fetches a relay key.
	keepCtx, stopKeep := context.WithCancel(ctx)
	defer stopKeep()
	go func() {
		tick := time.NewTicker(30 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-keepCtx.Done():
				return
			case <-tick.C:
				_, _, _ = conn.client.SendRequest("keepalive@openssh.com", false, nil)
			}
		}
	}()

	t.setStage(SSHStageProbing)
	probeCtx, cancelProbe := context.WithTimeout(ctx, 45*time.Second)
	probeFacts, err := t.callScript(probeCtx, conn.client, "probe", "-", strconv.Itoa(t.spec.ServerPort))
	cancelProbe()
	if err != nil {
		return nil, err
	}
	summary := parseProbeFacts(probeFacts)
	if summary.stateDir == "" {
		return nil, &SSHError{Kind: SSHErrInternal, Detail: "missing_state_dir"}
	}
	t.currentMirror = t.spec.MirrorURL

	// Read server.json best-effort before any restart so overwrite verification
	// can prove a fresh server generation.
	prevDiscovery, _ := t.readDiscoveryIfPresent(ctx, conn.client, summary.stateDir)
	runningLive, _ := t.checkRunningLoopbackOnce(ctx, conn.client, prevDiscovery)
	if runningLive {
		summary.running = true
	}
	summary.installed = summary.installed || summary.binPath != "" || summary.pathBin != "" || summary.running || prevDiscovery.PID > 0

	var targetManifest *update.Manifest
	var targetKey string
	doInstall := true
	if summary.installed {
		// Fetch target version for the prompt when possible, but do not block
		// the No-overwrite path on manifest availability or a keyless dev build.
		if tm, tk, mErr := t.checkTargetManifest(ctx, summary.arch); mErr == nil {
			targetManifest, targetKey = tm, tk
		}
		instVersion := summary.binVersion
		if instVersion == "" {
			instVersion = "?"
		}
		decision, err := t.askOverwrite(ctx, OverwritePromptInfo{
			BinPath:          summary.binPath,
			InstalledVersion: instVersion,
			TargetVersion:    manifestVersionOrEmpty(targetManifest),
			Running:          summary.running,
		})
		if err != nil {
			return nil, err
		}
		switch decision {
		case OverwriteKeep:
			doInstall = false
		case OverwriteReplace:
			doInstall = true
			if targetManifest == nil {
				tm, tk, mErr := t.checkTargetManifest(ctx, summary.arch)
				if mErr != nil {
					return nil, mErr
				}
				targetManifest, targetKey = tm, tk
			}
		default:
			return nil, context.Canceled
		}
	}

	if doInstall {
		t.setStage(SSHStageDownloading)
		if targetManifest == nil {
			tm, tk, mErr := t.checkTargetManifest(ctx, summary.arch)
			if mErr != nil {
				return nil, mErr
			}
			targetManifest, targetKey = tm, tk
		}
		art := targetManifest.ArtifactFor(targetKey, update.KindLinuxServer)
		if art == nil {
			return nil, &SSHError{Kind: SSHErrReleaseDownload, Detail: "artifact_missing"}
		}
		localPath, err := t.downloadLinuxBinary(ctx, targetManifest, targetKey)
		if err != nil {
			return nil, err
		}

		stageFacts, err := t.callScript(ctx, conn.client, "stage-dir")
		if err != nil {
			return nil, err
		}
		stageDir := stageFacts["stage_dir"]
		if err := validateRemoteStageDir(stageDir); err != nil {
			return nil, err
		}
		cleaned := false
		defer func() {
			if !cleaned {
				t.bestEffortCleanupStage(conn.client, stageDir)
			}
		}()

		t.setStage(SSHStageUploading)
		uploadCtx, cancelUpload := context.WithTimeout(ctx, 5*time.Minute)
		err = t.uploadBinary(uploadCtx, conn.client, localPath, stageDir+"/artemisd", art.Size)
		cancelUpload()
		if err != nil {
			return nil, err
		}

		t.setStage(SSHStageInstalling)
		applyCtx, cancelApply := context.WithTimeout(ctx, 2*time.Minute)
		_, err = t.callScript(applyCtx, conn.client, "apply",
			"1", stageDir, strconv.FormatInt(art.Size, 10), art.SHA256,
			summary.stateDir, strconv.Itoa(t.spec.ServerPort), strconv.Itoa(summary.existingPID), "")
		cancelApply()
		cleaned = true
		if err != nil {
			return nil, err
		}
	} else {
		t.setStage(SSHStageStarting)
		applyCtx, cancelApply := context.WithTimeout(ctx, 90*time.Second)
		_, err := t.callScript(applyCtx, conn.client, "apply",
			"0", "", "0", "", summary.stateDir, strconv.Itoa(t.spec.ServerPort), strconv.Itoa(summary.existingPID), summary.pathBin)
		cancelApply()
		if err != nil {
			return nil, err
		}
	}

	t.setStage(SSHStageStarting)
	actualPort, base, pin, meta, err := t.awaitServerReady(ctx, conn.client, summary.stateDir, doInstall, targetManifest, prevDiscovery.StartedAt)
	if err != nil {
		return nil, err
	}
	localToken, err := t.readLocalToken(ctx, conn.client, summary.stateDir)
	if err != nil {
		return nil, err
	}
	t.recordSecret(localToken)
	loopbackHTTP, loopbackTr := newLoopbackHTTPClient(conn.client, net.JoinHostPort("127.0.0.1", strconv.Itoa(actualPort)), pin)
	defer loopbackTr.CloseIdleConnections()

	directURL, err := SSHDirectCandidate(t.spec, actualPort)
	if err != nil {
		return nil, err
	}
	t.mu.Lock()
	t.directURL = directURL
	t.mu.Unlock()

	relayName := specHostLabel(t.spec.Host)

	// Direct reachability + claim, or user-guided relay. Retrying after an
	// invalid relay form returns to the relay prompt without re-running install.
	var lastRelayKind SSHErrorKind
	var lastRelayDetail string
	enrolledRelays := map[string]sshEnrolledRelay{}
	for {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		t.setStage(SSHStageProbingDirect)
		t.clearRelayError()
		_, directErr := t.probeDirect(ctx, directURL, pin)
		if directErr == nil {
			t.setStage(SSHStagePairing)
			grant, mErr := retryPairCall(ctx, 20*time.Second, 400*time.Millisecond, func(c context.Context) (*protocol.PairingGrant, error) {
				return t.mintPairing(c, loopbackHTTP, base, localToken, "direct")
			}, mintOrProbePairRetryable)
			if mErr != nil {
				return nil, t.classifyPairError(mErr, SSHErrPairFailed)
			}
			serverName := payloadServerName(grant.PairLink.Or(""), relayName)
			payload, pErr := roundTripDirectPayload(directURL, grant.Code, meta.Fingerprint, serverName)
			if pErr != nil {
				return nil, pErr
			}
			t.recordSecret(grant.Code, payload.Code)
			claim, cErr := retryPairCall(ctx, 15*time.Second, 500*time.Millisecond, func(c context.Context) (*sshClaimResult, error) {
				return t.claimPairContext(c, payload)
			}, claimPairRetryable)
			if cErr != nil {
				return nil, t.classifyPairError(cErr, SSHErrPairFailed)
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return &SSHPairedServer{
				Name:     clientkit.PairedServerName(payload, clientkit.PairClaim{DeviceName: claim.DeviceName}),
				Endpoint: clientkit.TrimEndpoint(directURL),
				Pin:      payload.Fingerprint, Token: claim.Token, DeviceID: claim.DeviceID,
				Link: LinkDirect,
			}, nil
		}
		var sk *SSHError
		if errors.As(directErr, &sk) {
			if sk.Kind == SSHErrTLSError || sk.Kind == SSHErrProtocolIncompatible {
				return nil, directErr // terminal: never route around a pin mismatch
			}
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}

		// Try an already-working relay stanza silently before asking the user.
		existingURL := t.existingRelayURL(ctx, loopbackHTTP, base, localToken)
		if existingURL != "" && !t.relayQuietTried {
			t.relayQuietTried = true
			res, used, qErr := t.tryExistingRelay(ctx, loopbackHTTP, base, localToken, existingURL)
			if qErr != nil {
				return nil, qErr // pin mismatch on existing relay fails closed
			}
			if used {
				return res, nil
			}
		}

		if lastRelayKind != "" {
			t.presentRelayError(lastRelayKind, lastRelayDetail)
		}
		preferredRelay := t.preferredRelayNorm()
		// Reuse the current active Server's relay service with a remembered
		// enrollment key: enroll a brand-new independent relay_id for the new
		// Server so the two Servers never contend for one control leg.
		if preferredRelay != "" && !t.relayReuseTried && t.opts.LookupRelayEnrollKey != nil {
			if key, ok := t.opts.LookupRelayEnrollKey(preferredRelay); ok && strings.TrimSpace(key) != "" {
				t.relayReuseTried = true
				t.recordSecret(key)
				res, k, d, pairErr := t.configureAndPairRelay(ctx, loopbackHTTP, base, localToken, pin, preferredRelay, key, relayName, meta.Fingerprint, enrolledRelays)
				if pairErr == nil && res != nil {
					if ctx.Err() != nil {
						return nil, ctx.Err()
					}
					return res, nil
				}
				if errors.Is(pairErr, context.Canceled) || ctx.Err() != nil {
					return nil, ctx.Err()
				}
				if k == SSHErrTLSError {
					return nil, pairErr
				}
				if k == SSHErrRelayEnrollUnauthorized && t.opts.ForgetRelayEnrollKey != nil {
					t.opts.ForgetRelayEnrollKey(preferredRelay)
				}
				if k != "" {
					t.presentRelayError(k, d)
				}
			}
		}

		suggestURL := preferredRelay
		if suggestURL == "" {
			suggestURL = strings.TrimSpace(t.opts.PreferredRelayURL)
		}
		if suggestURL == "" {
			suggestURL = existingURL
		}
		decision, rErr := t.askRelay(ctx, SSHRelayPromptInfo{
			DirectURL: directURL, ExistingRelayURL: existingURL, SuggestedRelayURL: suggestURL,
		})
		if rErr != nil {
			return nil, rErr
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		lastRelayKind, lastRelayDetail = "", ""
		switch decision.Action {
		case SSHRelayRetryDirect:
			continue
		case SSHRelayUseRelay:
			normRelayURL, enrollKey, vErr := ParseSSHRelayInput(decision.RelayURL, decision.EnrollKey)
			if vErr != nil {
				var se *SSHError
				if errors.As(vErr, &se) {
					lastRelayKind, lastRelayDetail = se.Kind, se.Detail
				} else {
					lastRelayKind = SSHErrRelayEnrollInvalid
				}
				continue
			}
			t.recordSecret(enrollKey)
			res, k, d, pairErr := t.configureAndPairRelay(ctx, loopbackHTTP, base, localToken, pin, normRelayURL, enrollKey, decision.Name, meta.Fingerprint, enrolledRelays)
			if pairErr != nil {
				if errors.Is(pairErr, context.Canceled) || ctx.Err() != nil {
					return nil, ctx.Err()
				}
				if k == SSHErrTLSError {
					return nil, pairErr
				}
				lastRelayKind, lastRelayDetail = k, d
				continue
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if decision.RememberKey && t.opts.SaveRelayEnrollKey != nil {
				t.opts.SaveRelayEnrollKey(normRelayURL, enrollKey)
			}
			return res, nil
		default:
			return nil, context.Canceled
		}
	}
}

func (t *SSHTask) preferredRelayNorm() string {
	raw := strings.TrimSpace(t.opts.PreferredRelayURL)
	if t.opts.ResolvePreferredRelayURL != nil {
		if v := strings.TrimSpace(t.opts.ResolvePreferredRelayURL()); v != "" {
			raw = v
		}
	}
	if raw == "" {
		return ""
	}
	norm, _, err := ValidateSSHRelayEnrollURL(raw)
	if err != nil {
		return ""
	}
	return norm
}

func parseSSHSignerIfNeeded(spec SSHConnectSpec) (ssh.Signer, error) {
	if spec.AuthMode != SSHAuthKey {
		return nil, nil
	}
	return parseSSHSigner(spec.PrivateKeyPEM, spec.KeyPassphrase)
}

func manifestVersionOrEmpty(m *update.Manifest) string {
	if m == nil {
		return ""
	}
	return m.Version
}

func parseProbeFacts(f map[string]string) remoteProbeSummary {
	s := remoteProbeSummary{
		stateDir: f["state_dir"], arch: f["arch"], binVersion: f["bin_version"],
		pathBin: f["path_bin"], xdgConfig: f["xdg_config"],
	}
	s.binPath = f["bin_path"]
	s.installed = f["bin_exists"] == "1" || s.pathBin != ""
	s.running = f["running"] == "1"
	if p, err := strconv.Atoi(f["pid"]); err == nil && p > 1 {
		s.existingPID = p
	}
	return s
}

func validateRemoteStageDir(dir string) error {
	if dir == "" || !strings.HasPrefix(dir, "/") || strings.Contains(dir, "\n") ||
		!strings.Contains(dir, "/.local/lib/artemis-stage/run.") || strings.Contains(dir[strings.Index(dir, "/run.")+5:], "/") {
		return &SSHError{Kind: SSHErrPathInvalid, Detail: "stage_dir"}
	}
	return nil
}

func (t *SSHTask) bestEffortCleanupStage(client *ssh.Client, stageDir string) {
	if validateRemoteStageDir(stageDir) != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, _ = t.callScript(ctx, client, "cleanup-stage", stageDir)
}

func (t *SSHTask) readDiscoveryIfPresent(ctx context.Context, client *ssh.Client, stateDir string) (sshServerDiscovery, error) {
	// Bound each cat attempt so a stuck exec channel cannot consume an entire
	// readiness or pairing budget on its own.
	readCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var d sshServerDiscovery
	err := t.readRemoteJSON(readCtx, client, stateDir+"/server.json", &d)
	return d, err
}

func (t *SSHTask) checkRunningLoopbackOnce(ctx context.Context, client *ssh.Client, d sshServerDiscovery) (bool, error) {
	if d.PID <= 1 || d.Fingerprint == "" {
		return false, nil
	}
	port, err := d.loopbackPort()
	if err != nil {
		return false, nil
	}
	pin, err := pinFromFingerprint(d.Fingerprint)
	if err != nil {
		return false, nil
	}
	hc, tr := newLoopbackHTTPClient(client, net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), pin)
	defer tr.CloseIdleConnections()
	ctxReq, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	_, err = t.fetchLoopbackMeta(ctxReq, hc, "https://127.0.0.1:"+strconv.Itoa(port), pin)
	return err == nil, nil
}

func (t *SSHTask) awaitServerReady(ctx context.Context, client *ssh.Client, stateDir string, doInstall bool, manifest *update.Manifest, previousStartedAt int64) (int, string, [32]byte, *protocol.Meta, error) {
	ctxReady, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	var lastErr error
	for {
		d, err := t.readDiscoveryIfPresent(ctxReady, client, stateDir)
		if err == nil && d.PID > 1 {
			if port, perr := d.loopbackPort(); perr == nil {
				if pin, pinErr := pinFromFingerprint(d.Fingerprint); pinErr == nil {
					hc, tr := newLoopbackHTTPClient(client, net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), pin)
					meta, mErr := t.fetchLoopbackMeta(ctxReady, hc, "https://127.0.0.1:"+strconv.Itoa(port), pin)
					tr.CloseIdleConnections()
					if mErr == nil && meta != nil {
						if doInstall && manifest != nil {
							if meta.ServerVersion != manifest.Version {
								lastErr = fmt.Errorf("server version %s, want %s", meta.ServerVersion, manifest.Version)
								select {
								case <-ctxReady.Done():
								case <-time.After(250 * time.Millisecond):
									continue
								}
							}
						}
						if doInstall && previousStartedAt > 0 && d.StartedAt < previousStartedAt {
							lastErr = errors.New("discovery timestamp did not advance")
							continue
						}
						localMajor, _ := protocol.MajorVersion(protocol.ProtocolVersion)
						remoteMajor, ok := protocol.MajorVersion(meta.ProtocolVersion)
						if !ok || remoteMajor != localMajor {
							return 0, "", pin, nil, &SSHError{Kind: SSHErrProtocolIncompatible}
						}
						return port, "https://127.0.0.1:" + strconv.Itoa(port), pin, meta, nil
					}
					lastErr = mErr
				}
			}
		}
		select {
		case <-ctxReady.Done():
			// Best-effort bounded tail from the server's rotating log.
			detail := ""
			tailCtx, cancelTail := context.WithTimeout(ctx, 5*time.Second)
			logTail, lerr := t.runRemoteCommand(tailCtx, client, "tail -c 8192 "+shellQuote(stateDir+"/logs/artemisd.log")+" 2>/dev/null")
			cancelTail()
			if lerr == nil {
				detail = redactSSHText(logTail, t.secretSnapshot())
			}
			if lastErr != nil {
				detail = strings.TrimSpace(detail + " " + redactSSHText(lastErr.Error(), t.secretSnapshot()))
			}
			return 0, "", [32]byte{}, nil, &SSHError{Kind: SSHErrStartTimeout, Detail: detail}
		case <-tick.C:
		}
	}
}

func (t *SSHTask) readLocalToken(ctx context.Context, client *ssh.Client, stateDir string) (string, error) {
	raw, err := t.runRemoteCommand(ctx, client, "cat "+shellQuote(stateDir+"/local-token"))
	if err != nil {
		return "", &SSHError{Kind: SSHErrPermissionDenied, Detail: "local_token"}
	}
	token := strings.TrimSpace(raw)
	decoded, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(decoded) != 32 {
		return "", &SSHError{Kind: SSHErrInternal, Detail: "local_token_invalid"}
	}
	return token, nil
}

func (t *SSHTask) probeDirect(ctx context.Context, endpoint string, pin [32]byte) (*protocol.Meta, error) {
	timeout := t.opts.DirectProbeTimeout
	if timeout <= 0 {
		timeout = 6 * time.Second
	}
	tr := &http.Transport{
		TLSClientConfig:    clientkit.PinnedTLSConfig(pin),
		ForceAttemptHTTP2:  false,
		DisableCompression: true,
		DialContext:        (&net.Dialer{Timeout: 4 * time.Second}).DialContext,
	}
	defer tr.CloseIdleConnections()
	hc := &http.Client{Transport: tr, Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	ctxReq, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctxReq, http.MethodGet, strings.TrimRight(endpoint, "/")+"/meta", nil)
	if err != nil {
		return nil, err
	}
	resp, err := hc.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err // network unreachable -> caller considers relay
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, &SSHError{Kind: SSHErrSSHUnreachable, Detail: "direct_status"}
	}
	var meta protocol.Meta
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&meta); err != nil {
		return nil, &SSHError{Kind: SSHErrProtocolIncompatible}
	}
	actualPin, err := protocol.ParseFingerprint(meta.Fingerprint)
	if err != nil || actualPin != pin || meta.Fingerprint != protocol.FormatFingerprint(pin) {
		return nil, &SSHError{Kind: SSHErrTLSError, Detail: "direct_fingerprint_mismatch"}
	}
	localMajor, _ := protocol.MajorVersion(protocol.ProtocolVersion)
	remoteMajor, ok := protocol.MajorVersion(meta.ProtocolVersion)
	if !ok || remoteMajor != localMajor {
		return nil, &SSHError{Kind: SSHErrProtocolIncompatible}
	}
	return &meta, nil
}

func roundTripDirectPayload(endpoint, code, fingerprint, serverName string) (clientkit.PairingPayload, error) {
	major, ok := protocol.MajorVersion(protocol.ProtocolVersion)
	if !ok {
		major = 1
	}
	p := clientkit.PairingPayload{
		Version: clientkit.PairLinkVersion, Endpoint: strings.TrimRight(endpoint, "/"),
		Code: code, Fingerprint: fingerprint, ProtocolMajor: major,
		ServerName: truncateServerName(serverName),
	}
	return canonicalizePayload(p)
}

func canonicalizePayload(p clientkit.PairingPayload) (clientkit.PairingPayload, error) {
	raw, err := clientkit.FormatPairLink(p)
	if err != nil {
		return clientkit.PairingPayload{}, err
	}
	return clientkit.ParsePairLink(raw)
}

func truncateServerName(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		name = "Server"
	}
	for len([]byte(name)) > 64 {
		runes := []rune(name)
		name = string(runes[:len(runes)-1])
	}
	return name
}

func payloadServerName(grantLink, fallback string) string {
	if grantLink != "" {
		if p, err := clientkit.ParsePairLink(grantLink); err == nil && strings.TrimSpace(p.ServerName) != "" {
			return p.ServerName
		}
	}
	return truncateServerName(fallback)
}

func specHostLabel(host string) string {
	if host == "" {
		return "Server"
	}
	return host
}

func (t *SSHTask) classifyPairError(err error, fallback SSHErrorKind) error {
	if err == nil {
		return nil
	}
	var pinErr *clientkit.PinMismatchError
	if errors.As(err, &pinErr) {
		return &SSHError{Kind: SSHErrTLSError, Detail: "certificate_pin_mismatch", err: err}
	}
	var se *SSHError
	if errors.As(err, &se) {
		return se
	}
	detail := "pairing"
	if cause := strings.TrimSpace(err.Error()); cause != "" {
		if runes := []rune(cause); len(runes) > 160 {
			cause = string(runes[:160])
		}
		detail = "pairing: " + redactSSHText(cause, t.secretSnapshot())
	}
	return &SSHError{Kind: fallback, Detail: detail, err: err}
}

func (t *SSHTask) tryExistingRelay(ctx context.Context, hc *http.Client, base, localToken, relayURL string) (*SSHPairedServer, bool, error) {
	ctxMint, cancel := context.WithTimeout(ctx, 10*time.Second)
	grant, err := t.mintPairing(ctxMint, hc, base, localToken, "relay")
	cancel()
	if err != nil || grant == nil || grant.PairLink.Or("") == "" {
		return nil, false, nil
	}
	payload, err := clientkit.ParsePairLink(grant.PairLink.Or(""))
	if err != nil || !payload.OverRelay() {
		return nil, false, nil
	}
	t.recordSecret(payload.Code)
	if _, err := t.probePairContext(ctx, payload); err != nil {
		var pinErr *clientkit.PinMismatchError
		if errors.As(err, &pinErr) {
			return nil, false, &SSHError{Kind: SSHErrTLSError}
		}
		return nil, false, nil
	}
	claim, err := t.claimPairContext(ctx, payload)
	if err != nil {
		var pinErr *clientkit.PinMismatchError
		if errors.As(err, &pinErr) {
			return nil, false, &SSHError{Kind: SSHErrTLSError}
		}
		return nil, false, nil
	}
	if ctx.Err() != nil {
		return nil, false, ctx.Err()
	}
	return relayPairedResult(payload, claim), true, nil
}

func relayPairedResult(payload clientkit.PairingPayload, claim *sshClaimResult) *SSHPairedServer {
	name := payload.ServerName
	if name == "" {
		name = claim.DeviceName
	}
	return &SSHPairedServer{
		Name: name, Endpoint: clientkit.TrimEndpoint(payload.RelayURL), Pin: payload.Fingerprint,
		Token: claim.Token, DeviceID: claim.DeviceID, Link: LinkRelay,
		RelayID: payload.RelayID, RelayTicket: claim.RelayTicket,
	}
}

type sshEnrolledRelay struct {
	relayID   string
	token     string
	enrollKey string
}

func (t *SSHTask) configureAndPairRelay(ctx context.Context, hc *http.Client, base, localToken string, pin [32]byte, relayURL, enrollKey, name, pinHex string, enrolled map[string]sshEnrolledRelay) (*SSHPairedServer, SSHErrorKind, string, error) {
	_ = pin
	_ = pinHex
	t.setStage(SSHStageConfiguringRelay)
	t.clearRelayError()
	// Reuse an identity this task already enrolled for the same relay URL and
	// key on later retry passes: re-enrolling fresh IDs per pass exhausts the
	// relay's per-IP enrollment rate limit and server capacity.
	normURL, _, _ := ValidateSSHRelayEnrollURL(relayURL)
	var relayID, token string
	cached, hasCached := enrolled[normURL]
	if hasCached && cached.enrollKey == enrollKey {
		relayID, token = cached.relayID, cached.token
	} else {
		var err error
		relayID, token, err = t.enrollOnRelay(ctx, relayURL, enrollKey, name)
		if err != nil {
			if ctx.Err() != nil {
				return nil, "", "", ctx.Err()
			}
			var se *SSHError
			if errors.As(err, &se) {
				return nil, se.Kind, redactSSHText(se.Detail, append(t.secretSnapshot(), enrollKey)), err
			}
			return nil, SSHErrRelayEnrollFailed, "", err
		}
		if enrolled != nil {
			enrolled[normURL] = sshEnrolledRelay{relayID: relayID, token: token, enrollKey: enrollKey}
		}
	}
	t.recordSecret(token)
	caps, err := t.patchLoopbackRelay(ctx, hc, base, localToken, map[string]any{
		"url": normURL, "relayId": relayID, "token": token, "name": strings.TrimSpace(name), "pairLink": "auto",
	})
	if err != nil {
		if ctx.Err() != nil {
			return nil, "", "", ctx.Err()
		}
		return nil, SSHErrRelayConfigFailed, redactSSHText(err.Error(), append(t.secretSnapshot(), token)), err
	}
	hasRelayCap := false
	for _, c := range caps {
		if c == protocol.CapabilityRelay {
			hasRelayCap = true
		}
	}
	if !hasRelayCap {
		return nil, SSHErrRelayUnavailable, "", nil
	}

	// Only a live control leg with a relay grant ack lets the server issue a
	// relay code; the leg dials asynchronously after the PATCH, and its first
	// connection may reconnect before settling. Retry within a bounded budget.
	grant, mErr := retryPairCall(ctx, 25*time.Second, 500*time.Millisecond, func(c context.Context) (*protocol.PairingGrant, error) {
		return t.mintPairing(c, hc, base, localToken, "relay")
	}, mintOrProbePairRetryable)
	if mErr != nil {
		if ctx.Err() != nil {
			return nil, "", "", ctx.Err()
		}
		return nil, SSHErrRelayUnavailable, redactSSHText(mErr.Error(), append(t.secretSnapshot(), token)), mErr
	}
	if grant == nil || grant.PairLink.Or("") == "" {
		return nil, SSHErrRelayUnavailable, "", nil
	}
	payload, err := clientkit.ParsePairLink(grant.PairLink.Or(""))
	if err != nil || !payload.OverRelay() {
		return nil, SSHErrRelayConfigFailed, "pair_payload_invalid", nil
	}
	t.recordSecret(payload.Code)
	t.setStage(SSHStagePairing)
	// The data tunnel leg comes up after the control leg: retry stream-open
	// refusals (e.g. tunnel_down) within a bounded budget before failing.
	if _, pErr := retryPairCall(ctx, 20*time.Second, 600*time.Millisecond, func(c context.Context) (*protocol.Meta, error) {
		return t.probePairContext(c, payload)
	}, mintOrProbePairRetryable); pErr != nil {
		if ctx.Err() != nil {
			return nil, "", "", ctx.Err()
		}
		var pinErr *clientkit.PinMismatchError
		if errors.As(pErr, &pinErr) {
			return nil, SSHErrTLSError, "certificate_pin_mismatch", pErr
		}
		return nil, SSHErrRelayProbeFailed, redactSSHText(pErr.Error(), t.secretSnapshot()), pErr
	}
	claim, cErr := retryPairCall(ctx, 15*time.Second, 700*time.Millisecond, func(c context.Context) (*sshClaimResult, error) {
		return t.claimPairContext(c, payload)
	}, claimPairRetryable)
	if cErr != nil {
		if ctx.Err() != nil {
			return nil, "", "", ctx.Err()
		}
		var pinErr *clientkit.PinMismatchError
		if errors.As(cErr, &pinErr) {
			return nil, SSHErrTLSError, "certificate_pin_mismatch", cErr
		}
		return nil, SSHErrPairFailed, redactSSHText(cErr.Error(), t.secretSnapshot()), cErr
	}
	return relayPairedResult(payload, claim), "", "", nil
}
