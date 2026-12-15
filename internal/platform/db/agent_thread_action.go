package db

import (
	"bytes"
	"encoding/json"
	"strings"
)

type reviewedFileChange struct {
	Path       string  `json:"path"`
	Kind       string  `json:"kind"`
	Before     *string `json:"before"`
	After      *string `json:"after"`
	ReplaceAll *bool   `json:"replaceAll"`
	Diff       *string `json:"diff"`
	MoveTo     *string `json:"moveTo"`
}

func (change reviewedFileChange) valid() bool {
	if strings.TrimSpace(change.Path) == "" {
		return false
	}
	switch change.Kind {
	case "edit":
		return change.Before != nil && change.After != nil && change.ReplaceAll != nil && change.Diff == nil && change.MoveTo == nil
	case "write":
		return change.Before == nil && change.After != nil && change.ReplaceAll == nil && change.Diff == nil && change.MoveTo == nil
	case "add", "update", "delete":
		return change.Before == nil && change.After == nil && change.ReplaceAll == nil && change.Diff != nil && strings.TrimSpace(*change.Diff) != "" && change.MoveTo == nil
	case "move":
		return change.Before == nil && change.After == nil && change.ReplaceAll == nil && change.MoveTo != nil && strings.TrimSpace(*change.MoveTo) != ""
	}
	return false
}

func (r storedRequest) validAction() bool {
	if r.Type != "approval_request" || len(r.Action) > 64<<10 {
		return false
	}
	var action struct {
		Type    string               `json:"type"`
		Command *string              `json:"command"`
		Cwd     *string              `json:"cwd"`
		Changes []reviewedFileChange `json:"changes"`
	}
	dec := json.NewDecoder(bytes.NewReader(r.Action))
	dec.DisallowUnknownFields()
	if dec.Decode(&action) != nil {
		return false
	}
	switch action.Type {
	case "command":
		return r.Kind == "command" && action.Changes == nil && action.Command != nil && strings.TrimSpace(*action.Command) != ""
	case "file_change":
		if r.Kind != "file-change" || len(action.Changes) == 0 || action.Command != nil || action.Cwd != nil {
			return false
		}
		for _, change := range action.Changes {
			if !change.valid() {
				return false
			}
		}
		return true
	}
	return false
}
