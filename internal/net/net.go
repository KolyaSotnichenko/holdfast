// Package net описує повідомлення між вузлами та інтерфейс Transport, через який
// вони ходять (NET-4). Реалізації: симулятор (internal/sim) і libp2p
// (internal/net/p2p).
package net

import (
	"errors"

	"github.com/KolyaSotnichenko/holdfast/internal/core"
)

// NodeID це публічний ключ вузла (ID-1).
type NodeID = core.PublicKey

// Protocol це назва протоколу з NET-2.
type Protocol string

const (
	ProtoSync    Protocol = "/holdfast/sync/1"
	ProtoStore   Protocol = "/holdfast/store/1"
	ProtoHost    Protocol = "/holdfast/host/1"
	ProtoAudit   Protocol = "/holdfast/audit/1"
	ProtoConsent Protocol = "/holdfast/consent/1"
)

// Protocols це всі протоколи повідомлень.
var Protocols = []Protocol{ProtoSync, ProtoStore, ProtoHost, ProtoAudit, ProtoConsent}

// Transport доставляє повідомлення. Повідомлення може загубитися, прийти двічі або
// не за чергою. Відправника автентифікує транспорт: той, хто отримує, бачить
// справжній NodeID.
type Transport interface {
	Send(to NodeID, p Protocol, raw []byte)
}

// ErrMessage: повідомлення не вдалося розібрати.
var ErrMessage = errors.New("net: bad message")
