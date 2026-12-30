//go:build !js

package store

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"go.etcd.io/bbolt"
	berrors "go.etcd.io/bbolt/errors"
)

// TempSuffix мають тимчасові файли WriteFile. Після аварії такий файл може лишитися.
const TempSuffix = ".tmp"

// WriteFile атомарно замінює файл: після аварії в ньому або старий вміст, або новий
// (STORE-3). Читати його може лише власник.
func WriteFile(path string, data []byte) (err error) {
	// Назва стала, щоб аварія не лишала по собі нових файлів.
	f, err := os.OpenFile(path+TempSuffix, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			f.Close()
			os.Remove(f.Name())
		}
	}()
	if _, err = f.Write(data); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = os.Rename(f.Name(), path); err != nil {
		return err
	}
	return SyncDir(filepath.Dir(path))
}

// SyncDir робить тривкими створення й перейменування файлів у теці.
func SyncDir(dir string) error {
	if runtime.GOOS == "windows" {
		return nil // там fsync теки неможливий, а NTFS веде журнал метаданих
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}

// InUse каже, чи відкрита база зараз якимось процесом. Файлу, якого немає, не
// створює.
func InUse(path string) (bool, error) {
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	db, err := bbolt.Open(path, 0o600, &bbolt.Options{Timeout: 100 * time.Millisecond})
	if errors.Is(err, berrors.ErrTimeout) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return false, db.Close()
}
