package ydoc

import (
	"math"
	"testing"

	"github.com/reearth/ygo/crdt"
)

func xmlStringAfterReload(t *testing.T, doc *Doc, root string) string {
	t.Helper()
	update, err := doc.Update()
	if err != nil {
		t.Fatal(err)
	}
	loaded := mustLoad(t, update, doc.GC())
	defer loaded.Destroy()
	x, err := loaded.XML(root)
	if err != nil {
		t.Fatal(err)
	}
	return x.String()
}

func TestXMLAttributesRenderAsYjsStringifiesThem(t *testing.T) {
	doc := New(false)
	defer doc.Destroy()
	x, err := doc.XML("page")
	if err != nil {
		t.Fatal(err)
	}
	err = doc.Change(nil, func(tx *Tx) {
		x.Insert(tx, 0, []XMLNode{{Element: "Heading", Attributes: map[string]any{
			"a_level": 2.0,
			"b_ratio": 0.5,
			"c_huge":  1e21,
			"d_nan":   math.NaN(),
			"e_up":    math.Inf(1),
			"f_down":  math.Inf(-1),
			"g_zero":  math.Copysign(0, -1),
			"h_on":    true,
			"i_none":  nil,
			"j_list":  []any{1.0, "a", nil},
			"k_whole": int64(7),
			"l_thing": map[string]any{"x": 1.0},
		}}})
	})
	if err != nil {
		t.Fatal(err)
	}
	want := `<heading a_level="2" b_ratio="0.5" c_huge="1e+21" d_nan="NaN" e_up="Infinity" f_down="-Infinity" g_zero="0" h_on="true" i_none="null" j_list="1,a," k_whole="7" l_thing="[object Object]"></heading>`
	if got := x.String(); got != want {
		t.Fatalf("rendered\n%s\nwant\n%s", got, want)
	}
	if got := xmlStringAfterReload(t, doc, "page"); got != want {
		t.Fatalf("after a reload rendered\n%s\nwant\n%s", got, want)
	}
}

func TestXMLTextFormatsRenderAsYjsWalksThem(t *testing.T) {
	doc := New(false)
	defer doc.Destroy()
	x, err := doc.XML("page")
	if err != nil {
		t.Fatal(err)
	}
	err = doc.Change(nil, func(tx *Tx) {
		x.Insert(tx, 0, []XMLNode{{Element: "p", Children: []XMLNode{{IsText: true, Text: []Delta{
			{Op: DeltaInsert, Insert: "plain "},
			{Op: DeltaInsert, Insert: "hi", Attributes: Attributes{
				"link": map[string]any{"href": "/x", "title": 3.0},
				"em":   "ab",
				"tags": []any{"x", 2.0},
				"bold": true,
			}},
		}}}}})
	})
	if err != nil {
		t.Fatal(err)
	}
	want := `<p>plain <bold><em 0="a" 1="b"><link href="/x" title="3"><tags 0="x" 1="2">hi</tags></link></em></bold></p>`
	if got := x.String(); got != want {
		t.Fatalf("rendered\n%s\nwant\n%s", got, want)
	}
	if got := xmlStringAfterReload(t, doc, "page"); got != want {
		t.Fatalf("after a reload rendered\n%s\nwant\n%s", got, want)
	}
}

func TestNonFiniteNumbersBecomeNullInJSONAsInJavaScript(t *testing.T) {
	doc := New(false)
	defer doc.Destroy()
	m, err := doc.Map("values")
	if err != nil {
		t.Fatal(err)
	}
	if err := doc.Change(nil, func(tx *Tx) {
		m.Set(tx, "nan", math.NaN())
		m.Set(tx, "inf", math.Inf(1))
		m.Set(tx, "one", 1.5)
	}); err != nil {
		t.Fatal(err)
	}
	raw, err := m.JSON()
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(raw), `{"inf":null,"nan":null,"one":1.5}`; got != want {
		t.Fatalf("JSON %s, want %s", got, want)
	}
}

func TestXMLAttributesHoldingBytesOrElementsRenderTheirText(t *testing.T) {
	doc := New(false)
	defer doc.Destroy()
	x, err := doc.XML("page")
	if err != nil {
		t.Fatal(err)
	}
	err = doc.Change(nil, func(tx *Tx) {
		x.Insert(tx, 0, []XMLNode{{Element: "figure", Attributes: map[string]any{"a_bytes": []byte{1, 2, 30}}}})
		figure := x.f.Children()[0].(*crdt.YXmlElement)
		inner := crdt.NewYXmlElement("span")
		figure.SetAttributeValue(tx.txn, "d_inner", inner)
		inner.SetAttributeValue(tx.txn, "id", "s1")
	})
	if err != nil {
		t.Fatal(err)
	}
	want := `<figure a_bytes="1,2,30" d_inner="<span id="s1"></span>"></figure>`
	if got := x.String(); got != want {
		t.Fatalf("rendered\n%s\nwant\n%s", got, want)
	}
}
