// Package traces is a server's trace ingest: OTLP/HTTP, protobuf and
// JSON, from the apps Dock runs (tracing over OTLP). Each request carries
// a service token (token.go) that names the org, project, environment,
// service and release its spans belong to; spans become analytics.Span
// lines in the server's spans spool, which the control plane forwards to
// the trace store.
//
// The ingest decodes only what it keeps, caps every span on the way in
// (names, attributes, events, a span's size) and masks the values of
// sensitive attributes before anything is stored (attrs.go). Past its
// caps it answers 200 with the spans counted as rejected (OTLP's partial
// success), so SDKs drop them instead of retrying: apps never wait and
// nothing queues without a bound.
package traces

import (
	"errors"
	"math"

	"google.golang.org/protobuf/encoding/protowire"
)

type rawSpan struct {
	traceID          [16]byte
	spanID, parentID uint64
	name             string
	kind             int
	start, end       uint64
	attrs            []attr
	events           []event
	statusCode       int
	statusMessage    string
}

type event struct {
	time  uint64
	name  string
	attrs []attr
}

type attr struct {
	key string
	val value
}

type value struct {
	kind valueKind
	s    string
	i    int64
	f    float64
	b    bool
	list []value
	kv   []attr
}

type valueKind uint8

const (
	valueNone valueKind = iota
	valueString
	valueBool
	valueInt
	valueDouble
	valueBytes
	valueList
	valueMap
)

var errBadProto = errors.New("the body isn't an OTLP ExportTraceServiceRequest")

const maxDepth = 8

const spanBudget = 2048

type budget int

func (b *budget) take() bool {
	if *b <= 0 {
		return false
	}
	*b--
	return true
}

func addEvent(events []event, e event) []event {
	if len(events) < maxEvents {
		return append(events, e)
	}
	if e.name == "exception" {
		for i := len(events) - 1; i >= 0; i-- {
			if events[i].name != "exception" {
				events[i] = e
				break
			}
		}
	}
	return events
}

func decodeProto(b []byte, add func(sp *rawSpan) error) error {
	return fields(b, func(num protowire.Number, typ protowire.Type, v []byte, _ uint64) error {
		if num != 1 || typ != protowire.BytesType {
			return nil
		}
		return fields(v, func(num protowire.Number, typ protowire.Type, v []byte, _ uint64) error {
			if num != 2 || typ != protowire.BytesType {
				return nil
			}
			return fields(v, func(num protowire.Number, typ protowire.Type, v []byte, _ uint64) error {
				if num != 2 || typ != protowire.BytesType {
					return nil
				}
				var sp rawSpan
				if err := decodeSpan(v, &sp); err != nil {
					return err
				}
				return add(&sp)
			})
		})
	})
}

func decodeSpan(b []byte, sp *rawSpan) error {
	bud := budget(spanBudget)
	return fields(b, func(num protowire.Number, typ protowire.Type, v []byte, n uint64) error {
		switch {
		case num == 1 && typ == protowire.BytesType && len(v) == 16:
			copy(sp.traceID[:], v)
		case num == 2 && typ == protowire.BytesType && len(v) == 8:
			sp.spanID = be64(v)
		case num == 4 && typ == protowire.BytesType && len(v) == 8:
			sp.parentID = be64(v)
		case num == 5 && typ == protowire.BytesType:
			sp.name = string(v)
		case num == 6 && typ == protowire.VarintType:
			sp.kind = int(n)
		case num == 7 && typ == protowire.Fixed64Type:
			sp.start = n
		case num == 8 && typ == protowire.Fixed64Type:
			sp.end = n
		case num == 9 && typ == protowire.BytesType:
			if len(sp.attrs) == maxAttrs {
				return nil
			}
			a, err := decodeKeyValue(v, 0, &bud)
			if err != nil {
				return err
			}
			sp.attrs = append(sp.attrs, a)
		case num == 11 && typ == protowire.BytesType:
			e, err := decodeEvent(v, &bud)
			if err != nil {
				return err
			}
			sp.events = addEvent(sp.events, e)
		case num == 15 && typ == protowire.BytesType:
			return fields(v, func(num protowire.Number, typ protowire.Type, v []byte, n uint64) error {
				switch {
				case num == 2 && typ == protowire.BytesType:
					sp.statusMessage = string(v)
				case num == 3 && typ == protowire.VarintType:
					sp.statusCode = int(n)
				}
				return nil
			})
		}
		return nil
	})
}

func decodeEvent(b []byte, bud *budget) (event, error) {
	var e event
	err := fields(b, func(num protowire.Number, typ protowire.Type, v []byte, n uint64) error {
		switch {
		case num == 1 && typ == protowire.Fixed64Type:
			e.time = n
		case num == 2 && typ == protowire.BytesType:
			e.name = string(v)
		case num == 3 && typ == protowire.BytesType:
			if len(e.attrs) == maxAttrs {
				return nil
			}
			a, err := decodeKeyValue(v, 0, bud)
			if err != nil {
				return err
			}
			e.attrs = append(e.attrs, a)
		}
		return nil
	})
	return e, err
}

func decodeKeyValue(b []byte, depth int, bud *budget) (attr, error) {
	var a attr
	err := fields(b, func(num protowire.Number, typ protowire.Type, v []byte, _ uint64) error {
		switch {
		case num == 1 && typ == protowire.BytesType:
			a.key = string(v)
		case num == 2 && typ == protowire.BytesType:
			var err error
			a.val, err = decodeAnyValue(v, depth, bud)
			return err
		}
		return nil
	})
	return a, err
}

func decodeAnyValue(b []byte, depth int, bud *budget) (value, error) {
	if depth >= maxDepth {
		return value{}, nil
	}
	var out value
	err := fields(b, func(num protowire.Number, typ protowire.Type, v []byte, n uint64) error {
		switch {
		case num == 1 && typ == protowire.BytesType:
			out = value{kind: valueString, s: string(v)}
		case num == 2 && typ == protowire.VarintType:
			out = value{kind: valueBool, b: n != 0}
		case num == 3 && typ == protowire.VarintType:
			out = value{kind: valueInt, i: int64(n)}
		case num == 4 && typ == protowire.Fixed64Type:
			out = value{kind: valueDouble, f: math.Float64frombits(n)}
		case num == 5 && typ == protowire.BytesType:
			out = value{kind: valueList}
			return fields(v, func(num protowire.Number, typ protowire.Type, v []byte, _ uint64) error {
				if num == 1 && typ == protowire.BytesType && len(out.list) < maxList && bud.take() {
					x, err := decodeAnyValue(v, depth+1, bud)
					if err != nil {
						return err
					}
					out.list = append(out.list, x)
				}
				return nil
			})
		case num == 6 && typ == protowire.BytesType:
			out = value{kind: valueMap}
			return fields(v, func(num protowire.Number, typ protowire.Type, v []byte, _ uint64) error {
				if num == 1 && typ == protowire.BytesType && len(out.kv) < maxList && bud.take() {
					a, err := decodeKeyValue(v, depth+1, bud)
					if err != nil {
						return err
					}
					out.kv = append(out.kv, a)
				}
				return nil
			})
		case num == 7 && typ == protowire.BytesType:
			out = value{kind: valueBytes, s: string(v)}
		}
		return nil
	})
	return out, err
}

func fields(b []byte, f func(num protowire.Number, typ protowire.Type, v []byte, n uint64) error) error {
	for len(b) > 0 {
		num, typ, k := protowire.ConsumeTag(b)
		if k < 0 {
			return errBadProto
		}
		b = b[k:]
		var v []byte
		var n uint64
		switch typ {
		case protowire.VarintType:
			n, k = protowire.ConsumeVarint(b)
		case protowire.Fixed64Type:
			n, k = protowire.ConsumeFixed64(b)
		case protowire.Fixed32Type:
			var x uint32
			x, k = protowire.ConsumeFixed32(b)
			n = uint64(x)
		case protowire.BytesType:
			v, k = protowire.ConsumeBytes(b)
		default:
			k = protowire.ConsumeFieldValue(num, typ, b)
		}
		if k < 0 {
			return errBadProto
		}
		b = b[k:]
		if err := f(num, typ, v, n); err != nil {
			return err
		}
	}
	return nil
}

func be64(b []byte) uint64 {
	return uint64(b[0])<<56 | uint64(b[1])<<48 | uint64(b[2])<<40 | uint64(b[3])<<32 |
		uint64(b[4])<<24 | uint64(b[5])<<16 | uint64(b[6])<<8 | uint64(b[7])
}
