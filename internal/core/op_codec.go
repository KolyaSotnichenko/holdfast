package core

// domainOp відрізняє підписи операцій від усіх інших підписів (ID-3).
const domainOp = "holdfast/op/v1"

// signedMessage це те, що покриває підпис: домен, нульовий байт і тіло. У доменах
// немає нульового байта, тому дві різні пари не дадуть однакового повідомлення.
func signedMessage(domain string, body []byte) []byte {
	msg := make([]byte, 0, len(domain)+1+len(body))
	msg = append(msg, domain...)
	msg = append(msg, 0)
	return append(msg, body...)
}

// encodeBody кодує всі поля, крім підпису.
func encodeBody(o *Op) []byte { return appendOp(o, false) }

// encodeOp кодує операцію повністю.
func encodeOp(o *Op) []byte { return appendOp(o, true) }

// appendOp записує поля в детермінованому порядку ключів із RFC 8949.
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

// decodeOp розбирає лише формат. Payload вказує на raw.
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
