package core

import "errors"

var (
	// ErrMalformed means the bytes are not the one deterministic encoding of
	// a well-formed operation or payload.
	ErrMalformed = errors.New("core: malformed encoding")
	// ErrVersion means the operation uses an unknown format version.
	ErrVersion = errors.New("core: unsupported version")
	// ErrBadSignature means the signature does not match the author and body.
	ErrBadSignature = errors.New("core: bad signature")
	// ErrPayloadTooLarge means the payload exceeds MaxPayload.
	ErrPayloadTooLarge = errors.New("core: payload too large")
	// ErrBadParents means the parent list breaks OP-1, OP-3 or OP-4.
	ErrBadParents = errors.New("core: bad parents")
	// ErrBadKind means the operation kind is unknown.
	ErrBadKind = errors.New("core: bad kind")
	// ErrBadManifest means the genesis operation or its manifest is invalid.
	ErrBadManifest = errors.New("core: bad manifest")
	// ErrBadACL means the payload of an acl operation is invalid.
	ErrBadACL = errors.New("core: bad acl payload")
)
