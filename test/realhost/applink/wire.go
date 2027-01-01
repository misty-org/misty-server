package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// shape is one of the background program's messages, as messages.rs describes it. Nothing here repeats that file, so
// a message that changes there changes here too.
type shape struct {
	variants []variant // An enum.
	fields   []field   // A struct.
}

type variant struct {
	name   string
	tuple  []string
	fields []field
}

type field struct{ name, kind string }

type shapes struct {
	named    map[string]shape
	protocol uint32
}

var (
	notes    = regexp.MustCompile(`(?m)//.*$`)
	marks    = regexp.MustCompile(`#\[[^\]]*\]`)
	declared = regexp.MustCompile(`pub (enum|struct) (\w+) \{`)
)

// readShapes reads messages.rs, and works out the number both sides greet each other with the way wire.rs does.
func readShapes(folder string) (*shapes, error) {
	messages, err := os.ReadFile(filepath.Join(folder, "messages.rs"))
	if err != nil {
		return nil, err
	}
	wire, err := os.ReadFile(filepath.Join(folder, "wire.rs"))
	if err != nil {
		return nil, err
	}
	s := &shapes{named: map[string]shape{}, protocol: 0x811c9dc5}
	for _, source := range [][]byte{messages, wire} {
		for _, b := range source {
			if b != '\r' {
				s.protocol = (s.protocol ^ uint32(b)) * 0x01000193
			}
		}
	}
	text := marks.ReplaceAllString(notes.ReplaceAllString(string(messages), ""), "")
	for _, at := range declared.FindAllStringSubmatchIndex(text, -1) {
		kind, name, parts := text[at[2]:at[3]], text[at[4]:at[5]], split(inside(text[at[1]-1:]))
		if kind == "struct" {
			s.named[name] = shape{fields: fieldsOf(parts)}
			continue
		}
		var all []variant
		for _, part := range parts {
			one := variant{name: part}
			if open := strings.IndexAny(part, "({"); open >= 0 {
				one.name = strings.TrimSpace(part[:open])
				if within := split(inside(part[open:])); part[open] == '(' {
					one.tuple = within
				} else {
					one.fields = fieldsOf(within)
				}
			}
			all = append(all, one)
		}
		s.named[name] = shape{variants: all}
	}
	return s, nil
}

// inside is what stands between the first bracket and the one that closes it.
func inside(text string) string {
	depth := 0
	for at, c := range text {
		switch c {
		case '(', '{', '<':
			depth++
		case ')', '}', '>':
			if depth--; depth == 0 {
				return text[1:at]
			}
		}
	}
	return ""
}

// split cuts at the commas that aren't inside brackets.
func split(text string) (parts []string) {
	depth, from := 0, 0
	for at, c := range text + "," {
		switch c {
		case '(', '{', '<':
			depth++
		case ')', '}', '>':
			depth--
		case ',':
			if depth == 0 {
				if part := strings.TrimSpace(text[from:at]); part != "" {
					parts = append(parts, part)
				}
				from = at + 1
			}
		}
	}
	return parts
}

func fieldsOf(parts []string) (all []field) {
	for _, part := range parts {
		name, kind, _ := strings.Cut(strings.TrimPrefix(part, "pub "), ":")
		all = append(all, field{strings.TrimSpace(name), strings.TrimSpace(kind)})
	}
	return all
}

// generic takes a type such as Option<String> apart.
func generic(kind string) (string, []string) {
	open := strings.IndexByte(kind, '<')
	if open < 0 {
		return kind[strings.LastIndexByte(kind, ':')+1:], nil
	}
	return kind[strings.LastIndexByte(kind[:open], ':')+1 : open], split(inside(kind[open:]))
}

func number(out []byte, n uint64) []byte {
	switch {
	case n < 251:
		return append(out, byte(n))
	case n <= math.MaxUint16:
		return binary.LittleEndian.AppendUint16(append(out, 251), uint16(n))
	case n <= math.MaxUint32:
		return binary.LittleEndian.AppendUint32(append(out, 252), uint32(n))
	}
	return binary.LittleEndian.AppendUint64(append(out, 253), n)
}

// encode writes JSON, as serde writes it, in the background program's own format (bincode).
func (s *shapes) encode(out []byte, kind string, value any) (_ []byte, err error) {
	name, of := generic(kind)
	switch name {
	case "String", "PathBuf":
		text, ok := value.(string)
		if !ok {
			return nil, fmt.Errorf("%v isn't a text", value)
		}
		return append(number(out, uint64(len(text))), text...), nil
	case "bool":
		if value == true {
			return append(out, 1), nil
		}
		return append(out, 0), nil
	case "u16", "u32", "u64", "usize":
		n, _ := value.(float64)
		return number(out, uint64(n)), nil
	case "Option":
		if value == nil {
			return append(out, 0), nil
		}
		return s.encode(append(out, 1), of[0], value)
	case "Vec":
		items, _ := value.([]any)
		out = number(out, uint64(len(items)))
		for _, item := range items {
			if out, err = s.encode(out, of[0], item); err != nil {
				return nil, err
			}
		}
		return out, nil
	case "BTreeMap":
		pairs, _ := value.(map[string]any)
		out = number(out, uint64(len(pairs)))
		for key, item := range pairs {
			if out, err = s.encode(append(number(out, uint64(len(key))), key...), of[1], item); err != nil {
				return nil, err
			}
		}
		return out, nil
	case "Result":
		return s.encodeVariant(out, name, results(of), value)
	}
	found, ok := s.named[name]
	switch {
	case !ok:
		return nil, fmt.Errorf("messages.rs has no %s", kind)
	case found.variants != nil:
		return s.encodeVariant(out, name, found.variants, value)
	}
	return s.encodeFields(out, found.fields, value)
}

func results(of []string) []variant {
	return []variant{{name: "Ok", tuple: of[:1]}, {name: "Err", tuple: of[1:]}}
}

func (s *shapes) encodeFields(out []byte, fields []field, value any) (_ []byte, err error) {
	given, _ := value.(map[string]any)
	for _, field := range fields {
		if out, err = s.encode(out, field.kind, given[field.name]); err != nil {
			return nil, fmt.Errorf("%s: %w", field.name, err)
		}
	}
	return out, nil
}

func (s *shapes) encodeVariant(out []byte, kind string, variants []variant, value any) ([]byte, error) {
	name, _ := value.(string)
	if tagged, ok := value.(map[string]any); ok {
		for name, value = range tagged {
		}
	}
	for n, variant := range variants {
		if variant.name != name {
			continue
		}
		out = number(out, uint64(n))
		if len(variant.tuple) == 1 {
			return s.encode(out, variant.tuple[0], value)
		}
		return s.encodeFields(out, variant.fields, value)
	}
	return nil, fmt.Errorf("messages.rs has no %s::%s", kind, name)
}

// reader reads a message of the background program back into JSON.
type reader struct {
	*shapes
	rest []byte
}

var errShort = errors.New("a message ended too early")

func (r *reader) take(n uint64) []byte {
	if n > uint64(len(r.rest)) {
		panic(errShort)
	}
	part := r.rest[:n]
	r.rest = r.rest[n:]
	return part
}

func (r *reader) number() uint64 {
	switch first := r.take(1)[0]; first {
	case 251:
		return uint64(binary.LittleEndian.Uint16(r.take(2)))
	case 252:
		return uint64(binary.LittleEndian.Uint32(r.take(4)))
	case 253:
		return binary.LittleEndian.Uint64(r.take(8))
	default:
		return uint64(first)
	}
}

func (s *shapes) decode(raw []byte, kind string) (value any, err error) {
	defer func() {
		if why := recover(); why != nil {
			err = fmt.Errorf("%s: %v", kind, why)
		}
	}()
	return (&reader{s, raw}).read(kind), nil
}

func (r *reader) read(kind string) any {
	name, of := generic(kind)
	switch name {
	case "String", "PathBuf":
		return string(r.take(r.number()))
	case "bool":
		return r.take(1)[0] == 1
	case "u8":
		return r.take(1)[0]
	case "u16", "u32", "u64", "usize":
		return r.number()
	case "i32", "i64":
		n := r.number()
		return int64(n>>1) ^ -int64(n&1)
	case "Option":
		if r.take(1)[0] == 0 {
			return nil
		}
		return r.read(of[0])
	case "Vec":
		items := []any{}
		for range r.number() {
			items = append(items, r.read(of[0]))
		}
		return items
	case "BTreeMap":
		pairs := map[string]any{}
		for range r.number() {
			key, _ := r.read(of[0]).(string)
			pairs[key] = r.read(of[1])
		}
		return pairs
	case "Result":
		return r.readVariant(results(of))
	}
	found, ok := r.named[name]
	switch {
	case !ok:
		panic("messages.rs has no " + kind)
	case found.variants != nil:
		return r.readVariant(found.variants)
	}
	return r.readFields(found.fields)
}

func (r *reader) readFields(fields []field) any {
	out := map[string]any{}
	for _, field := range fields {
		out[field.name] = r.read(field.kind)
	}
	return out
}

func (r *reader) readVariant(variants []variant) any {
	n := r.number()
	if n >= uint64(len(variants)) {
		panic(fmt.Sprintf("there is no kind %d", n))
	}
	switch variant := variants[n]; {
	case len(variant.tuple) == 1:
		return map[string]any{variant.name: r.read(variant.tuple[0])}
	case variant.fields != nil:
		return map[string]any{variant.name: r.readFields(variant.fields)}
	default:
		return variant.name
	}
}
