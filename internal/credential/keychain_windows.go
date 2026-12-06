//go:build windows

package credential

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"syscall"
	"unsafe"

	"github.com/ijkzen/artemis/internal/secret"
)

const (
	credTypeGeneric         = 1
	credPersistLocalMachine = 2
	windowsErrorNotFound    = syscall.Errno(1168) // ERROR_NOT_FOUND
)

var (
	modadvapi32        = syscall.NewLazyDLL("advapi32.dll")
	procCredReadW      = modadvapi32.NewProc("CredReadW")
	procCredWriteW     = modadvapi32.NewProc("CredWriteW")
	procCredDeleteW    = modadvapi32.NewProc("CredDeleteW")
	procCredEnumerateW = modadvapi32.NewProc("CredEnumerateW")
	procCredFree       = modadvapi32.NewProc("CredFree")
)

// windowsFiletime mirrors FILETIME.
type windowsFiletime struct {
	LowDateTime  uint32
	HighDateTime uint32
}

// windowsCredential mirrors CREDENTIALW.
type windowsCredential struct {
	Flags              uint32
	Type               uint32
	TargetName         *uint16
	Comment            *uint16
	LastWritten        windowsFiletime
	CredentialBlobSize uint32
	CredentialBlob     *byte
	Persist            uint32
	AttributeCount     uint32
	Attributes         uintptr
	TargetAlias        *uint16
	UserName           *uint16
}

// windowsKeychain stores one generic credential per item in the Windows
// Credential Manager.
type windowsKeychain struct{}

// platformKeychain returns the Windows Credential Manager backend.
func platformKeychain() Keychain { return windowsKeychain{} }

// Available implements Keychain. advapi32 is always present.
func (windowsKeychain) Available(context.Context) error { return nil }

func windowsTarget(service, account string) string {
	return service + "/" + account
}

// Get implements Keychain.
func (windowsKeychain) Get(_ context.Context, service, account string) (secret.Secret, error) {
	target, err := syscall.UTF16PtrFromString(windowsTarget(service, account))
	if err != nil {
		return secret.Secret{}, fmt.Errorf("%w: encode Windows credential target", ErrUnavailable)
	}
	var credential *windowsCredential
	ok, _, callErr := procCredReadW.Call(
		uintptr(unsafe.Pointer(target)), credTypeGeneric, 0,
		uintptr(unsafe.Pointer(&credential)))
	if ok == 0 {
		if errors.Is(callErr, windowsErrorNotFound) {
			return secret.Secret{}, ErrNotFound
		}
		return secret.Secret{}, fmt.Errorf("%w: read Windows credential: %v", ErrUnavailable, callErr)
	}
	defer func() { _, _, _ = procCredFree.Call(uintptr(unsafe.Pointer(credential))) }()
	if credential.CredentialBlobSize == 0 || credential.CredentialBlob == nil {
		return secret.Secret{}, ErrNotFound
	}
	data := unsafe.Slice(credential.CredentialBlob, credential.CredentialBlobSize)
	return secret.New(string(data)), nil
}

// Set implements Keychain.
func (windowsKeychain) Set(_ context.Context, service, account string, value secret.Secret) error {
	target, err := syscall.UTF16PtrFromString(windowsTarget(service, account))
	if err != nil {
		return fmt.Errorf("%w: encode Windows credential target", ErrUnavailable)
	}
	user, err := syscall.UTF16PtrFromString(account)
	if err != nil {
		return fmt.Errorf("%w: encode Windows credential account", ErrUnavailable)
	}
	blob := []byte(value.Value())
	var blobPtr *byte
	if len(blob) > 0 {
		blobPtr = &blob[0]
	}
	credential := windowsCredential{
		Type:               credTypeGeneric,
		TargetName:         target,
		UserName:           user,
		Persist:            credPersistLocalMachine,
		CredentialBlobSize: uint32(len(blob)),
		CredentialBlob:     blobPtr,
	}
	ok, _, callErr := procCredWriteW.Call(uintptr(unsafe.Pointer(&credential)), 0)
	runtime.KeepAlive(blob)
	if ok == 0 {
		return fmt.Errorf("%w: write Windows credential: %v", ErrUnavailable, callErr)
	}
	return nil
}

// Delete implements Keychain.
func (windowsKeychain) Delete(_ context.Context, service, account string) error {
	target, err := syscall.UTF16PtrFromString(windowsTarget(service, account))
	if err != nil {
		return fmt.Errorf("%w: encode Windows credential target", ErrUnavailable)
	}
	ok, _, callErr := procCredDeleteW.Call(
		uintptr(unsafe.Pointer(target)), credTypeGeneric, 0)
	if ok == 0 {
		if errors.Is(callErr, windowsErrorNotFound) {
			return ErrNotFound
		}
		return fmt.Errorf("%w: delete Windows credential: %v", ErrUnavailable, callErr)
	}
	return nil
}

// Names implements keychainEnumerator. It lists the Artemis credential
// targets in the Credential Manager by their target prefix and never reads a
// secret blob.
func (windowsKeychain) Names(_ context.Context) ([]string, error) {
	filter, err := syscall.UTF16PtrFromString(windowsTargetFilter)
	if err != nil {
		return nil, fmt.Errorf("%w: encode Windows credential filter", ErrUnavailable)
	}
	var count uint32
	var list **windowsCredential
	ok, _, callErr := procCredEnumerateW.Call(
		uintptr(unsafe.Pointer(filter)), 0,
		uintptr(unsafe.Pointer(&count)), uintptr(unsafe.Pointer(&list)))
	if ok == 0 {
		if errors.Is(callErr, windowsErrorNotFound) {
			return nil, nil
		}
		return nil, fmt.Errorf("%w: enumerate Windows credentials: %v", ErrUnavailable, callErr)
	}
	defer func() { _, _, _ = procCredFree.Call(uintptr(unsafe.Pointer(list))) }()
	names := make([]string, 0, count)
	for _, credential := range unsafe.Slice(list, count) {
		target, err := windowsTargetName(credential)
		if err != nil {
			continue
		}
		if name, ok := strings.CutPrefix(target, windowsTargetPrefix); ok && name != "" {
			names = append(names, name)
		}
	}
	return names, nil
}

// windowsTargetPrefix is the Credential Manager target prefix naming every
// Artemis item: the service, a slash, and any account.
const windowsTargetPrefix = Service + "/"

// windowsTargetFilter is the CredEnumerateW filter for that prefix. The
// Credential Manager only treats a filter as a TargetName prefix when it ends
// with an asterisk (CredEnumerateW: "the filter specifies a name prefix
// followed by an asterisk"); a bare prefix matches no target at all, so the
// filter carries the wildcard and windowsTargetPrefix stays bare for the cut.
const windowsTargetFilter = windowsTargetPrefix + "*"

// windowsTargetName reads a credential's NUL-terminated target name.
func windowsTargetName(credential *windowsCredential) (string, error) {
	if credential == nil || credential.TargetName == nil {
		return "", fmt.Errorf("%w: Windows credential has no target", ErrUnavailable)
	}
	length := 0
	for pointer := credential.TargetName; *pointer != 0; pointer = (*uint16)(unsafe.Pointer(uintptr(unsafe.Pointer(pointer)) + 2)) {
		length++
	}
	return syscall.UTF16ToString(unsafe.Slice(credential.TargetName, length)), nil
}
