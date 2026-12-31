package core

import (
	"errors"

	"github.com/KolyaSotnichenko/holdfast/internal/cbor"
)

var (
	// ErrMalformed: байти не є єдиним детермінованим кодуванням правильної
	// операції чи payload.
	ErrMalformed = cbor.ErrMalformed
	// ErrVersion: невідома версія формату.
	ErrVersion = errors.New("core: unsupported version")
	// ErrBadSignature: підпис не відповідає автору й тілу операції.
	ErrBadSignature = errors.New("core: bad signature")
	// ErrPayloadTooLarge: payload більший за MaxPayload.
	ErrPayloadTooLarge = errors.New("core: payload too large")
	// ErrBadParents: список батьків порушує OP-1, OP-3 або OP-4.
	ErrBadParents = errors.New("core: bad parents")
	// ErrBadKind: невідомий тип операції.
	ErrBadKind = errors.New("core: bad kind")
	// ErrBadManifest: genesis або його маніфест неправильний.
	ErrBadManifest = errors.New("core: bad manifest")
	// ErrBadACL: неправильний payload acl-операції.
	ErrBadACL = errors.New("core: bad acl payload")
	// ErrBadJoin: неправильний payload операції join.
	ErrBadJoin = errors.New("core: bad join payload")
)

// Помилки, які залежать від простору операції.
var (
	// ErrWrongSpace: операція належить іншому простору.
	ErrWrongSpace = errors.New("core: operation from another space")
	// ErrInvalidParent: одного з предків відхилено, тож операція ніколи не
	// стане валідною.
	ErrInvalidParent = errors.New("core: invalid parent")
	// ErrForbidden: автор не мав права створити цю операцію.
	ErrForbidden = errors.New("core: forbidden")
)
