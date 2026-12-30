// Package replica реалізує хост і легкий клієнт: згоду, вибір активних хостів,
// квитанції, ремонт і аудит (розділи 8 і 9 SPEC). Вузол це машина станів в одному
// циклі подій. Час, мережу, диск і випадковість він отримує через sync.Env.
package replica

import (
	"time"

	"github.com/KolyaSotnichenko/holdfast/internal/core"
	"github.com/KolyaSotnichenko/holdfast/internal/net"
	"github.com/KolyaSotnichenko/holdfast/internal/sync"
)

// Config це параметри з розділу 17 SPEC.
type Config struct {
	Sync sync.Config

	Heartbeat   time.Duration
	Suspect     time.Duration // мовчання, після якого хост підозрілий
	Down        time.Duration // T_down
	HeadsEvery  time.Duration // звірка голів (SYNC-4)
	Subscribed  time.Duration // скільки діє підписка (SYNC-3)
	Surplus     time.Duration // T_surplus
	Hold        time.Duration // T_hold
	HoldMargin  time.Duration // запас перед кінцем обіцянки
	LeaveGrace  time.Duration // скільки віддавати дані після відмови (HOST-4)
	BehindAfter time.Duration // скільки терпіти розбіжність голів (LC-3)
	AuditEvery  time.Duration // T_audit
	AuditSample int
	AuditWrong  int // стільки неправильних відповідей роблять хост ненадійним
	AuditSilent int // стільки запитів без відповіді теж
	RetryMin    time.Duration
	RetryMax    time.Duration
}

// DefaultConfig це типові значення.
var DefaultConfig = Config{
	Sync:        sync.DefaultConfig,
	Heartbeat:   10 * time.Second,
	Suspect:     35 * time.Second,
	Down:        10 * time.Minute,
	HeadsEvery:  time.Minute,
	Subscribed:  150 * time.Second,
	Surplus:     10 * time.Minute,
	Hold:        5 * time.Minute,
	HoldMargin:  30 * time.Second,
	LeaveGrace:  24 * time.Hour,
	BehindAfter: time.Minute,
	AuditEvery:  time.Hour,
	AuditSample: 16,
	AuditWrong:  3,
	AuditSilent: 10,
	RetryMin:    5 * time.Second,
	RetryMax:    time.Minute,
}

// EventKind це тип Event.
type EventKind int

const (
	EventAccepted   EventKind = iota // операція в графі
	EventRejected                    // операція невалідна, причина в Err
	EventReceipt                     // хост видав квитанцію
	EventDrop                        // хост видаляє простір; Hosts підтвердили копію після Since
	EventLeft                        // хост видаляє простір, бо згоди більше немає
	EventSaved                       // клієнт зібрав W квитанцій
	EventUnreliable                  // хост Node не пройшов аудит
	EventReliable                    // хост Node знову пройшов аудит
	EventDiskFailed                  // диск повернув помилку, вузол зупинився
)

// Event повідомляє, що сталося у вузлі. Потрібен застосунку й симулятору.
type Event struct {
	Kind  EventKind
	Space core.ID
	Op    core.ID
	Node  net.NodeID
	Hosts []net.NodeID
	Since time.Time
	Unfit bool // для EventDrop: хост видаляє копію, бо сам непридатний
	Err   error
}

// Observer отримує події. Викликати з нього методи вузла не можна.
type Observer func(Event)

// Faster ділить усі проміжки часу на n. Лише для тестів зі справжніми процесами
// (D-29).
func (c Config) Faster(n time.Duration) Config {
	for _, d := range []*time.Duration{&c.Sync.PullTimeout, &c.Heartbeat, &c.Suspect, &c.Down, &c.HeadsEvery,
		&c.Subscribed, &c.Surplus, &c.Hold, &c.HoldMargin, &c.LeaveGrace, &c.BehindAfter, &c.AuditEvery, &c.RetryMin, &c.RetryMax} {
		*d /= n
	}
	return c
}
