package core

import "github.com/KolyaSotnichenko/holdfast/internal/cbor"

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
		b = cbor.AppendHead(b, cbor.MajorMap, 7)
	} else {
		b = cbor.AppendHead(b, cbor.MajorMap, 6)
	}
	b = cbor.AppendHead(cbor.AppendText(b, "v"), cbor.MajorUint, Version)
	if withSig {
		b = cbor.AppendBytes(cbor.AppendText(b, "sig"), o.sig[:])
	}
	b = cbor.AppendText(cbor.AppendText(b, "kind"), string(o.body.Kind))
	b = cbor.AppendBytes(cbor.AppendText(b, "space"), o.body.Space[:])
	b = cbor.AppendBytes(cbor.AppendText(b, "author"), o.author[:])
	b = cbor.AppendHead(cbor.AppendText(b, "parents"), cbor.MajorArray, uint64(len(o.body.Parents)))
	for _, p := range o.body.Parents {
		b = cbor.AppendBytes(b, p[:])
	}
	return cbor.AppendBytes(cbor.AppendText(b, "payload"), o.body.Payload)
}

// decodeOp розбирає лише формат. Payload вказує на raw.
func decodeOp(raw []byte) (*Op, error) {
	o := new(Op)
	r := cbor.NewReader(raw)
	if n := r.Head(cbor.MajorMap); r.Err() == nil && n != 7 {
		r.Malformed("%d fields", n)
	}
	r.Key("v")
	if v := r.Head(cbor.MajorUint); r.Err() == nil && v != Version {
		r.Fail(ErrVersion)
	}
	r.Key("sig")
	r.Fixed(o.sig[:])
	r.Key("kind")
	o.body.Kind = Kind(r.Text())
	r.Key("space")
	r.Fixed(o.body.Space[:])
	r.Key("author")
	r.Fixed(o.author[:])
	r.Key("parents")
	n := r.Head(cbor.MajorArray)
	if r.Err() == nil && n > MaxParents {
		r.Fail(ErrBadParents)
	}
	for i := uint64(0); i < n && r.Err() == nil; i++ {
		var p ID
		r.Fixed(p[:])
		o.body.Parents = append(o.body.Parents, p)
	}
	r.Key("payload")
	o.body.Payload = r.Bytes()
	if err := r.Done(); err != nil {
		return nil, err
	}
	return o, nil
}
