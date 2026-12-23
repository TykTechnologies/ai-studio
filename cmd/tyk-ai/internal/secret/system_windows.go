package secret

import (
	"context"
	"errors"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// System is the operating system's store, nil when there is none.
func System() Store { return credentialManager{} }

// credentialManager is Windows Credential Manager (wincred.h).
type credentialManager struct{}

var (
	advapi32    = windows.NewLazySystemDLL("advapi32.dll")
	credReadW   = advapi32.NewProc("CredReadW")
	credWriteW  = advapi32.NewProc("CredWriteW")
	credDeleteW = advapi32.NewProc("CredDeleteW")
	credFree    = advapi32.NewProc("CredFree")
)

const (
	credTypeGeneric         = 1
	credPersistLocalMachine = 2       // this machine, this user; does not roam
	credMaxBlob             = 5 * 512 // CRED_MAX_CREDENTIAL_BLOB_SIZE
)

// credential is CREDENTIALW.
type credential struct {
	flags              uint32
	typ                uint32
	targetName         *uint16
	comment            *uint16
	lastWritten        windows.Filetime
	credentialBlobSize uint32
	credentialBlob     *byte
	persist            uint32
	attributeCount     uint32
	attributes         uintptr
	targetAlias        *uint16
	userName           *uint16
}

func target(key string) (*uint16, error) { return windows.UTF16PtrFromString(service + "/" + key) }

func (credentialManager) Name() string { return "credential-manager" }

func (credentialManager) Get(_ context.Context, key string) (string, error) {
	name, err := target(key)
	if err != nil {
		return "", err
	}
	var cred *credential
	ok, _, err := credReadW.Call(uintptr(unsafe.Pointer(name)), credTypeGeneric, 0, uintptr(unsafe.Pointer(&cred)))
	if ok == 0 {
		if errors.Is(err, syscall.Errno(windows.ERROR_NOT_FOUND)) {
			return "", ErrNotFound
		}
		return "", err
	}
	defer func() { _, _, _ = credFree.Call(uintptr(unsafe.Pointer(cred))) }()
	if cred.credentialBlobSize == 0 {
		return "", nil
	}
	return string(unsafe.Slice(cred.credentialBlob, cred.credentialBlobSize)), nil
}

func (credentialManager) Set(_ context.Context, key, secret string) error {
	if secret == "" || len(secret) > credMaxBlob {
		return errors.New("the tokens do not fit in Credential Manager")
	}
	name, err := target(key)
	if err != nil {
		return err
	}
	user, err := windows.UTF16PtrFromString(key)
	if err != nil {
		return err
	}
	blob := []byte(secret)
	cred := credential{typ: credTypeGeneric, targetName: name, userName: user, persist: credPersistLocalMachine,
		credentialBlobSize: uint32(len(blob)), credentialBlob: &blob[0]}
	if ok, _, err := credWriteW.Call(uintptr(unsafe.Pointer(&cred)), 0); ok == 0 {
		return err
	}
	return nil
}

func (credentialManager) Delete(_ context.Context, key string) error {
	name, err := target(key)
	if err != nil {
		return err
	}
	if ok, _, err := credDeleteW.Call(uintptr(unsafe.Pointer(name)), credTypeGeneric, 0); ok == 0 && !errors.Is(err, syscall.Errno(windows.ERROR_NOT_FOUND)) {
		return err
	}
	return nil
}
