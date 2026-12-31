//go:build darwin && apptest

package main

// Збірка для перевірок: app/test/mac.mjs керує сторінкою через стандартний ввід. У випуску цього
// коду немає.

// #cgo CFLAGS: -DHOLDFAST_TEST
import "C"
