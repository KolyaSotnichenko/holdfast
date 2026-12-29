package core

// domainOp separates operation signatures from every other kind (ID-3).
const domainOp = "holdfast/op/v1"

// signedMessage is what a signature covers: the domain, a zero byte and the
// body. Domains contain no zero byte, so no two pairs give the same message.
func signedMessage(domain string, body []byte) []byte {
	msg := make([]byte, 0, len(domain)+1+len(body))
	msg = append(msg, domain...)
	msg = append(msg, 0)
	return append(msg, body...)
}

// encodeBody encodes every field except the signature.
func encodeBody(o *Op) []byte { return appendOp(o, false) }

// encodeOp encodes the whole operation.
func encodeOp(o *Op) []byte { return appendOp(o, true) }

// appendOp writes the fields in the deterministic key order of RFC 8949.
func appendOp(o *Op, withSig bool) []byte {
	b := make([]byte, 0, len(o.body.Payload)+1<<10)
	if withSig {
		b = appendHead(b, majorMap, 7)
	} else {
		b = appendHead(b, majorMap, 6)
	}
	b = appendHead(appendText(b, "v"), majorUint, Version)
	if withSig {
		b = appendBytes(appendText(b, "sig"), o.sig[:])
	}
	b = appendText(appendText(b, "kind"), string(o.body.Kind))
	b = appendBytes(appendText(b, "space"), o.body.Space[:])
	b = appendBytes(appendText(b, "author"), o.author[:])
	b = appendHead(appendText(b, "parents"), majorArray, uint64(len(o.body.Parents)))
	for _, p := range o.body.Parents {
		b = appendBytes(b, p[:])
	}
	return appendBytes(appendText(b, "payload"), o.body.Payload)
}

// decodeOp parses the format only. The payload aliases raw.
func decodeOp(raw []byte) (*Op, error) {
	o := new(Op)
	r := reader{data: raw}
	if n := r.head(majorMap); r.err == nil && n != 7 {
		r.malformed("%d fields", n)
	}
	r.key("v")
	if v := r.head(majorUint); r.err == nil && v != Version {
		r.fail(ErrVersion)
	}
	r.key("sig")
	r.fixed(o.sig[:])
	r.key("kind")
	o.body.Kind = Kind(r.text())
	r.key("space")
	r.fixed(o.body.Space[:])
	r.key("author")
	r.fixed(o.author[:])
	r.key("parents")
	n := r.head(majorArray)
	if r.err == nil && n > MaxParents {
		r.fail(ErrBadParents)
	}
	for i := uint64(0); i < n && r.err == nil; i++ {
		var p ID
		r.fixed(p[:])
		o.body.Parents = append(o.body.Parents, p)
	}
	r.key("payload")
	o.body.Payload = r.bytes()
	if err := r.done(); err != nil {
		return nil, err
	}
	return o, nil
}
