package ydoc

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/reearth/ygo/crdt"
)

func nestedXMLMeta(t *testing.T, doc *Doc) any {
	t.Helper()
	out, err := doc.JSON()
	if err != nil {
		t.Fatal(err)
	}
	raw, ok := out["meta"].(json.RawMessage)
	if !ok {
		t.Fatalf("meta is %T", out["meta"])
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatal(err)
	}
	return value
}

func TestRestoreBringsBackXMLHeldInsideMapsAndArrays(t *testing.T) {
	doc := New(false)
	defer doc.Destroy()
	meta, err := doc.Map("meta")
	if err != nil {
		t.Fatal(err)
	}
	if err := doc.Change(nil, func(tx *Tx) {
		blocks := crdt.NewArrayPrelim()
		meta.m.Set(tx.txn, "blocks", blocks)
		paragraph := crdt.NewYXmlElement("p")
		blocks.InsertType(tx.txn, 0, paragraph)
		paragraph.SetAttributeValue(tx.txn, "class", "lead")
		words := crdt.NewYXmlText()
		paragraph.InsertText(tx.txn, 0, words)
		words.Insert(tx.txn, 0, "hello", crdt.Attributes{"bold": true})
		emphasis := crdt.NewYXmlElement("em")
		paragraph.InsertElement(tx.txn, 1, emphasis)
		emphasis.SetAttributeValue(tx.txn, "tone", "soft")
		pairs := crdt.NewArrayPrelim()
		blocks.PushType(tx.txn, pairs)
		pairs.Push(tx.txn, []any{"left", "right"})
		caption := crdt.NewYXmlText()
		blocks.PushType(tx.txn, caption)
		caption.Insert(tx.txn, 0, "caption", nil)
		note := crdt.NewYXmlElement("aside")
		meta.m.Set(tx.txn, "note", note)
		note.SetAttributeValue(tx.txn, "level", 2.0)
	}); err != nil {
		t.Fatal(err)
	}
	saved, err := doc.Update()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"blocks": []any{`<p class="lead"><bold>hello</bold><em tone="soft"></em></p>`, []any{"left", "right"}, "caption"},
		"note":   `<aside level="2"></aside>`,
	}
	if got := nestedXMLMeta(t, doc); !reflect.DeepEqual(got, want) {
		t.Fatalf("JSON before the change %#v, want %#v", got, want)
	}

	if err := doc.Change(nil, func(tx *Tx) {
		meta.Set(tx, "blocks", "replaced")
		meta.Set(tx, "note", "gone")
	}); err != nil {
		t.Fatal(err)
	}
	if got := nestedXMLMeta(t, doc); reflect.DeepEqual(got, want) {
		t.Fatal("the change did not change the document")
	}

	if err := doc.Restore(saved, nil); err != nil {
		t.Fatal(err)
	}
	if got := nestedXMLMeta(t, doc); !reflect.DeepEqual(got, want) {
		t.Fatalf("restored %#v, want %#v", got, want)
	}
}
