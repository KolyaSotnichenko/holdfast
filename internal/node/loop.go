package node

import "time"

// loop виконує всі події вузла по черзі в одній горутині: логіка в replica і sync не
// має блокувань.
type loop struct {
	events chan func()
	quit   chan struct{} // закрито: нові події не приймаються
	done   chan struct{} // закрито: горутина завершилася
	before func()        // викликається перед кожною подією
}

func newLoop() *loop {
	return &loop{events: make(chan func(), 256), quit: make(chan struct{}), done: make(chan struct{}), before: func() {}}
}

func (l *loop) run() {
	defer close(l.done)
	for {
		select {
		case <-l.quit:
			return
		case f := <-l.events:
			l.before()
			f()
		}
	}
}

// post ставить подію в чергу. Чекає, якщо черга повна. Повертає false, якщо цикл
// зупинено.
func (l *loop) post(f func()) bool {
	select {
	case <-l.quit:
		return false
	default:
	}
	select {
	case l.events <- f:
		return true
	case <-l.quit:
		return false
	}
}

// do виконує f у циклі й чекає на завершення. Із самого циклу викликати не можна.
func (l *loop) do(f func()) bool {
	finished := make(chan struct{})
	if !l.post(func() { defer close(finished); f() }) {
		return false
	}
	select {
	case <-finished:
		return true
	case <-l.done:
		select {
		case <-finished:
			return true
		default:
			return false
		}
	}
}

const (
	clockSkew   = 5 * time.Second
	clockWindow = time.Minute
)

// clockWatch помічає, що монотонний годинник розійшовся із системним: комп'ютер спав
// або час перевели (REP-5b).
type clockWatch struct {
	read func() (mono time.Duration, wall time.Time)
	mono time.Duration
	wall time.Time
}

var processStart = time.Now()

func systemClocks() (time.Duration, time.Time) {
	now := time.Now()
	return now.Sub(processStart), now.Round(0) // Round прибирає монотонну частину
}

func newClockWatch(read func() (time.Duration, time.Time)) *clockWatch {
	c := &clockWatch{read: read}
	c.mono, c.wall = read()
	return c
}

// jumped каже, чи розійшлися годинники від минулої точки відліку. Точку час від часу
// пересуваємо, щоб звичайне підлаштування годинника не накопичувалося.
func (c *clockWatch) jumped() bool {
	mono, wall := c.read()
	passed := mono - c.mono
	skew := (wall.Sub(c.wall) - passed).Abs()
	if skew > clockSkew || passed > clockWindow {
		c.mono, c.wall = mono, wall
	}
	return skew > clockSkew
}
