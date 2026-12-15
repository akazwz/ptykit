//go:build amd64 || arm64

package ptykit

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"golang.org/x/sys/windows"
)

const (
	conptyVersion = "1.25.261109001"

	imageFileMachineAMD64 = 0x8664
	imageFileMachineARM64 = 0xaa64
)

// conptyFile is an embedded file and its expected hash. The data is a
// string, in the image's read-only data: as a []byte it is writable data,
// which Windows charges to every process's commit (2.3 MB) though never
// written.
type conptyFile struct {
	name   string
	data   string
	sha256 string
}

// conptyAPI is the loaded conpty.dll.
type conptyAPI struct {
	create, resize, release, close *windows.Proc
}

var (
	conptyMu    sync.Mutex
	conptyCache *conptyAPI
	// lockedFiles keeps the files open. See loadConPTYFiles.
	lockedFiles []*os.File
)

// loadConPTY extracts and loads the bundled ConPTY once per process. Transient
// failures are not cached, so a later Start can retry.
func loadConPTY() (*conptyAPI, error) {
	conptyMu.Lock()
	defer conptyMu.Unlock()
	if conptyCache != nil {
		return conptyCache, nil
	}
	api, err := loadConPTYFiles()
	if err != nil {
		return nil, fmt.Errorf("load bundled ConPTY: %w", err)
	}
	conptyCache = api
	return api, nil
}

func loadConPTYFiles() (*conptyAPI, error) {
	base, err := windows.KnownFolderPath(windows.FOLDERID_LocalAppData, 0)
	if err != nil {
		return nil, err
	}
	host, arch, err := nativeHost()
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(base, "ptykit", "conpty", conptyVersion+"-"+conptyDLL.sha256[:8]+"-"+arch)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	// conpty.dll looks for OpenConsole.exe next to itself first, and silently
	// falls back to the console host of the system if it finds none. Both files
	// stay open without write or delete sharing for the life of the process, so
	// they cannot be changed or removed after they are verified.
	dll, err := ensureFile(dir, conptyDLL)
	if err != nil {
		return nil, err
	}
	exe, err := ensureFile(dir, host)
	if err != nil {
		dll.Close()
		return nil, err
	}
	var h windows.Handle
	ok := false
	defer func() {
		if !ok {
			if h != 0 {
				windows.FreeLibrary(h)
			}
			exe.Close()
			dll.Close()
		}
	}()

	h, err = windows.LoadLibraryEx(dll.Name(), 0,
		windows.LOAD_LIBRARY_SEARCH_DLL_LOAD_DIR|windows.LOAD_LIBRARY_SEARCH_SYSTEM32)
	if err != nil {
		return nil, err
	}
	lib := &windows.DLL{Name: dll.Name(), Handle: h}
	var api conptyAPI
	for _, p := range []struct {
		dst  **windows.Proc
		name string
	}{
		{&api.create, "ConptyCreatePseudoConsole"},
		{&api.resize, "ConptyResizePseudoConsole"},
		{&api.release, "ConptyReleasePseudoConsole"},
		{&api.close, "ConptyClosePseudoConsole"},
	} {
		if *p.dst, err = lib.FindProc(p.name); err != nil {
			return nil, err
		}
	}
	lockedFiles = []*os.File{dll, exe}
	ok = true
	return &api, nil
}

// nativeHost returns the console host for the machine, which can differ from
// the architecture of this process.
func nativeHost() (conptyFile, string, error) {
	var process, native uint16
	if err := windows.IsWow64Process2(windows.CurrentProcess(), &process, &native); err != nil {
		return conptyFile{}, "", err
	}
	if host, ok := consoleHosts[native]; ok {
		arch := "x64"
		if native == imageFileMachineARM64 {
			arch = "arm64"
		}
		return host, arch, nil
	}
	return conptyFile{}, "", fmt.Errorf("machine type %#x: %w", native, errors.ErrUnsupported)
}

// ensureFile makes sure that dir holds f with the right content, and returns it
// open. Other processes may be doing the same.
func ensureFile(dir string, f conptyFile) (*os.File, error) {
	path := filepath.Join(dir, f.name)
	var last error
	for attempt := range 20 {
		if attempt > 0 {
			time.Sleep(25 * time.Millisecond)
		}
		file, err := openVerified(path, f)
		if err == nil {
			return file, nil
		}
		last = err
		if err := replaceFile(path, f.data); err != nil {
			last = errors.Join(last, err)
		}
	}
	return nil, fmt.Errorf("%s: %w", f.name, last)
}

// openVerified opens a file, denying others write and delete access, and
// checks its content.
func openVerified(path string, f conptyFile) (*os.File, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil,
		windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, err
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		windows.CloseHandle(h)
		return nil, err
	}
	file := os.NewFile(uintptr(h), path)
	if info.FileAttributes&(windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DIRECTORY) != 0 {
		file.Close()
		return nil, errors.New("not a regular file")
	}
	sum := sha256.New()
	if _, err := io.Copy(sum, file); err != nil {
		file.Close()
		return nil, err
	}
	if hex.EncodeToString(sum.Sum(nil)) != f.sha256 {
		file.Close()
		return nil, errors.New("content does not match")
	}
	return file, nil
}

// replaceFile writes a complete file and moves it into place.
func replaceFile(path string, data string) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "tmp-*")
	if err != nil {
		return err
	}
	_, err = tmp.WriteString(data)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		os.Remove(tmp.Name())
	}
	return err
}
