//go:build !darwin

// Команда holdfast-app це застосунок для macOS (розділ 20 SPEC). Для Android він лежить у app/android.
package main

import (
	"fmt"
	"os"
)

func main() {
	fmt.Fprintln(os.Stderr, "holdfast-app: this application is for macOS only")
	os.Exit(1)
}
