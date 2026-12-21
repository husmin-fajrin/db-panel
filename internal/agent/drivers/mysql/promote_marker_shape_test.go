package mysql

import (
	"slices"
	"testing"
)

// TestMarkerGrantNamesShape (ruling R282, N-1): every dbp- schema a grant
// names is read out of the lines, a table grant in a dbp- schema included;
// an unquoted dbp- object cannot be named (whole false); and the -u markers
// among the names are the ones a shape error notes.
func TestMarkerGrantNamesShape(t *testing.T) {
	u := lockMarkerNameU("aaaaaaaabbbbccccddddeeeeeeeeeeee", "0a1b2c3d4e5f6071", 1700000000)
	cases := []struct {
		name  string
		lines []string
		names []string
		whole bool
		uuids []string
	}{
		{"two markers, one -u", []string{
			"GRANT USAGE ON *.* TO `dbpanel_repl`@`%`",
			"GRANT SELECT ON `dbp-nobody`.* TO `dbpanel_repl`@`%`",
			"GRANT SELECT ON `" + u + "`.* TO `dbpanel_repl`@`%`",
		}, []string{"dbp-nobody", u}, true, []string{"aaaaaaaabbbbccccddddeeeeeeeeeeee"}},
		{"a table grant in a -u schema", []string{
			"GRANT SELECT ON `dbp-nobody`.* TO `dbpanel_repl`@`%`",
			"GRANT SELECT ON `" + u + "`.`t` TO `dbpanel_repl`@`%`",
		}, []string{"dbp-nobody", u}, true, []string{"aaaaaaaabbbbccccddddeeeeeeeeeeee"}},
		{"a table grant in another dbp- schema", []string{
			"GRANT SELECT ON `dbp-zz`.`t` TO `dbpanel_repl`@`%`",
		}, []string{"dbp-zz"}, true, nil},
		{"a dbp- table in another schema names nothing", []string{
			"GRANT SELECT ON `app`.`dbp-x` TO `dbpanel_repl`@`%`",
		}, nil, true, nil},
		{"unquoted: cannot be named", []string{
			"GRANT SELECT ON dbp-x.* TO `dbpanel_repl`@`%`",
		}, nil, false, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			names, whole := markerGrantNames(c.lines)
			if !slices.Equal(names, c.names) || whole != c.whole {
				t.Fatalf("names %q whole %v, want %q %v", names, whole, c.names, c.whole)
			}
			var uuids []string
			for _, m := range (&errMarkerShape{names: names, whole: whole}).leaseMarkers() {
				uuids = append(uuids, m.UUID)
			}
			if !slices.Equal(uuids, c.uuids) {
				t.Errorf("-u markers %q, want %q", uuids, c.uuids)
			}
		})
	}
}
