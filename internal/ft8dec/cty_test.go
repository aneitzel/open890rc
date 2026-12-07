package ft8dec

import "testing"

func TestCallCountry(t *testing.T) {
	for _, c := range []struct{ call, want string }{
		{"DL1ABC", "Germany"}, {"K1ABC", "United States"}, {"W9XYZ", "United States"}, {"JA1ABC", "Japan"},
		{"HB9ABC", "Switzerland"}, {"G4ABC", "England"}, {"F5ABC", "France"}, {"VE3ABC", "Canada"}, {"<DL1ABC>", "Germany"},
		{"DL1ABC/P", "Germany"}, {"PJ4/NA2AA", "Bonaire"}, {"KH6ABC", "Hawaii"}, {"EA8ABC", "Canary Islands"},
		{"<...>", ""}, {"", ""},
	} {
		if got := callCountry(c.call); got != c.want {
			t.Errorf("callCountry(%q) = %q, want %q", c.call, got, c.want)
		}
	}
}

func TestCallContinent(t *testing.T) {
	for _, c := range []struct{ call, want string }{
		{"DL1ABC", "EU"}, {"K1ABC", "NA"}, {"JA1ABC", "AS"}, {"VE3ABC", "NA"}, {"PJ4/NA2AA", "SA"},
		{"", ""}, {"<...>", ""},
	} {
		if got := CallContinent(c.call); got != c.want {
			t.Errorf("CallContinent(%q) = %q, want %q", c.call, got, c.want)
		}
	}
}
