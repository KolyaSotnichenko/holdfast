// Команда holdfast-copies це помічник для телефона (LC-9). Запускає її застосунок для Android:
// тека з копіями в аргументі, план у першому рядку stdin. Стан пише в stdout, по рядку JSON на
// кожну зміну. Працює, доки є що робити, але не довше за -limit. Коли stdin закрито, зупиняється:
// так вона не переживе застосунку, який її запустив.
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"runtime/debug"
	"time"

	"github.com/KolyaSotnichenko/holdfast/internal/node"
	"github.com/KolyaSotnichenko/holdfast/internal/replica"
)

func main() {
	dir := flag.String("dir", "", "folder for the copies")
	// Android дає одній роботі планувальника близько 10 хвилин.
	limit := flag.Duration("limit", 8*time.Minute, "how long to work")
	flag.Parse()
	if err := run(*dir, *limit, os.Stdin, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "holdfast-copies:", err)
		os.Exit(1)
	}
}

func run(dir string, limit time.Duration, in io.Reader, out, logs io.Writer) error {
	if dir == "" {
		return fmt.Errorf("-dir is required")
	}
	input := bufio.NewReader(in)
	line, err := input.ReadBytes('\n')
	if err != nil {
		return fmt.Errorf("plan: %w", err)
	}
	var plan node.Plan
	if err := json.Unmarshal(line, &plan); err != nil {
		return fmt.Errorf("plan: %w", err)
	}
	stop := make(chan struct{})
	go func() {
		io.Copy(io.Discard, input)
		close(stop)
	}()
	// Операції лежать у пам'яті. Не даємо смітникові подвоїти їхній розмір.
	debug.SetGCPercent(30)
	h, err := node.OpenHelper(node.Options{Dir: dir, Replica: replica.DefaultConfig,
		Logf: func(format string, args ...any) { fmt.Fprintf(logs, format+"\n", args...) }}, plan)
	if err != nil {
		return err
	}
	defer h.Close()
	encoder := json.NewEncoder(out)
	if err := h.Run(limit, stop, func(s node.HelperStatus) { encoder.Encode(s) }); err != nil {
		return err
	}
	return h.Close()
}
