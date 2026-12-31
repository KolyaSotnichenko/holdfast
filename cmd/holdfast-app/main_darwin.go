//go:build darwin

// Команда holdfast-app це застосунок для macOS (розділ 20 SPEC): вікно із сторінками, які лежать у
// самому застосунку, ключі в Keychain і хост, коли людина ділиться місцем. Вікно описує shell.m.
package main

/*
#cgo CFLAGS: -fobjc-arc -mmacosx-version-min=13.0
#cgo LDFLAGS: -mmacosx-version-min=13.0 -framework Cocoa -framework WebKit -framework Security -framework ServiceManagement
#include <stdlib.h>
#include "shell.h"
*/
import "C"

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"unsafe"

	"github.com/KolyaSotnichenko/holdfast/internal/app"
	"github.com/KolyaSotnichenko/holdfast/internal/replica"
)

// Cocoa працює лише в головному потоці.
func init() { runtime.LockOSThread() }

var (
	opened  = make(chan struct{}) // закрито, коли current або openErr відомі
	current *app.App
	openErr error
)

func main() {
	config, err := os.UserConfigDir()
	if err != nil {
		log.Fatal(err)
	}
	id := C.hfBundleID()
	dir := filepath.Join(config, C.GoString(id))
	C.free(unsafe.Pointer(id))
	// Keychain може спитати дозволу, тому вікна це не затримує.
	go func() {
		defer close(opened)
		current, openErr = app.Open(app.Options{Dir: dir, Vault: keychain{}, Replica: replica.DefaultConfig, Free: free,
			Sharing: func(on bool) { C.hfSetSharing(C.bool(on)) }, Logf: log.Printf})
		if openErr != nil {
			log.Print(openErr)
		}
	}()
	C.hfRun()
}

//export hfCall
func hfCall(method, args *C.char) *C.char {
	<-opened
	if openErr != nil {
		return C.CString(fmt.Sprintf(`{"error":%q,"code":"error"}`, openErr.Error()))
	}
	return C.CString(string(current.CallJSON(C.GoString(method), []byte(C.GoString(args)))))
}

//export hfClose
func hfClose() {
	select {
	case <-opened:
		if current != nil {
			current.Close()
		}
	default: // ще чекаємо на Keychain, хоста немає
	}
}

// free повертає вільне місце на диску, де лежить або лежатиме dir.
func free(dir string) (uint64, error) {
	var s syscall.Statfs_t
	for {
		err := syscall.Statfs(dir, &s)
		if err == nil {
			return s.Bavail * uint64(s.Bsize), nil
		}
		parent := filepath.Dir(dir)
		if err != syscall.ENOENT || parent == dir {
			return 0, err
		}
		dir = parent
	}
}

// keychain це один запис у Keychain користувача (GUI-2).
type keychain struct{}

const errNotFound = -25300 // errSecItemNotFound

func (keychain) Load() ([]byte, error) {
	var data unsafe.Pointer
	var size C.int
	switch status := C.hfSecretLoad(&data, &size); status {
	case 0:
		defer C.free(data)
		return C.GoBytes(data, size), nil
	case errNotFound:
		return nil, app.ErrNoSecret
	default:
		return nil, fmt.Errorf("keychain: error %d", int(status))
	}
}

func (keychain) Save(secret []byte) error {
	data := C.CBytes(secret)
	defer C.free(data)
	if status := C.hfSecretSave(data, C.int(len(secret))); status != 0 {
		return fmt.Errorf("keychain: error %d", int(status))
	}
	return nil
}
