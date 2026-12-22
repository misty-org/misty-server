package ydoc

func (d *Doc) JSON() (map[string]any, error) {
	update, err := d.Update()
	if err != nil {
		return nil, err
	}
	copied, err := Load(binaryAsAny(update), d.gc)
	if err != nil {
		return nil, err
	}
	defer copied.Destroy()
	roots, err := copied.Roots()
	if err != nil {
		return nil, err
	}
	out := map[string]any{}
	err = copied.run(func() error {
		for _, root := range roots {
			var value any
			switch root.Kind {
			case KindText:
				out[root.Name] = copied.doc.GetText(root.Name).ToString()
				continue
			case KindXML:
				out[root.Name] = xmlFragmentString(copied.doc.GetXmlFragment(root.Name))
				continue
			case KindMap:
				value = copied.doc.GetMap(root.Name)
			case KindArray:
				value = copied.doc.GetArray(root.Name)
			}
			raw, err := marshalShared(value)
			if err != nil {
				return err
			}
			out[root.Name] = raw
		}
		return nil
	})
	return out, err
}
