package collab

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
)

const (
	maxOptionBytes = 4096
	maxFileIDBytes = 128
)

var ErrBadOptions = errors.New("collab: the options could not be read")

type Options struct {
	File    string
	History bool
	GC      bool
	Mode    string
}

type optionsJSON struct {
	File    *string `json:"file,omitempty"`
	History bool    `json:"history"`
	GC      bool    `json:"gc"`
	Mode    string  `json:"mode,omitempty"`
}

func (o Options) JSON() json.RawMessage {
	out := map[string]any{"history": o.History, "gc": o.GC}
	if o.File != "" {
		out["file"] = o.File
	}
	if o.Mode != "" {
		out["mode"] = o.Mode
	}
	raw, _ := json.Marshal(out)
	return raw
}

func ParseStoredOptions(raw []byte) Options {
	var stored optionsJSON
	if json.Unmarshal(raw, &stored) != nil {
		return Options{GC: true}
	}
	out := Options{History: stored.History, GC: stored.GC, Mode: stored.Mode}
	if stored.File != nil {
		out.File = *stored.File
	}
	return out
}

type Requested struct {
	File    *string
	History *bool
	GC      *bool
	Mode    *string
}

func ParseRequested(raw json.RawMessage) (Requested, error) {
	var requested Requested
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return requested, nil
	}
	if len(trimmed) > maxOptionBytes {
		return Requested{}, ErrBadOptions
	}
	fields := map[string]json.RawMessage{}
	if json.Unmarshal(trimmed, &fields) != nil {
		return Requested{}, ErrBadOptions
	}
	for name, value := range fields {
		switch name {
		case "file":
			var file string
			if json.Unmarshal(value, &file) != nil {
				return Requested{}, ErrBadOptions
			}
			file = strings.TrimSpace(file)
			if file == "" || len(file) > maxFileIDBytes {
				return Requested{}, ErrBadOptions
			}
			requested.File = &file
		case "history":
			var history bool
			if json.Unmarshal(value, &history) != nil {
				return Requested{}, ErrBadOptions
			}
			requested.History = &history
		case "gc":
			var gc bool
			if json.Unmarshal(value, &gc) != nil {
				return Requested{}, ErrBadOptions
			}
			requested.GC = &gc
		case "project", "sealed":
			return Requested{}, ErrBadOptions
		case "mode":
			var mode string
			if json.Unmarshal(value, &mode) != nil {
				return Requested{}, ErrBadOptions
			}
			mode = strings.TrimSpace(mode)
			if mode != "" && mode != "yjs" && mode != "oplog" {
				return Requested{}, ErrBadOptions
			}
			if mode == "yjs" {
				mode = ""
			}
			requested.Mode = &mode
		}
	}
	return requested, nil
}

func (r Requested) New() Options {
	options := Options{GC: true}
	if r.File != nil {
		options.File = *r.File
	}
	if r.Mode != nil {
		options.Mode = *r.Mode
	}
	if r.History != nil {
		options.History = *r.History
	}
	if r.GC != nil {
		options.GC = *r.GC
	}
	return options
}

func (r Requested) Fits(o Options) bool {
	if r.File != nil && *r.File != o.File {
		return false
	}
	if r.Mode != nil && *r.Mode != o.Mode {
		return false
	}
	if r.History != nil && *r.History != o.History {
		return false
	}
	if r.GC != nil && *r.GC != o.GC {
		return false
	}
	return true
}
