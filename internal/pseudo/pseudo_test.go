package pseudo

import (
	"strings"
	"testing"
)

func people() *Pseudonymiser {
	return New([]Person{
		{Role: Client, Names: Names("Mary", "Smith")},
		{Role: Staff, Names: Names("Will", "Rose")},
		{Role: Family, Names: Names("Tom", "Smith")},
	})
}

func TestNames(t *testing.T) {
	got := Names(" Mary ", "Smith")
	if strings.Join(got, "|") != "Mary Smith|Mary|Smith" {
		t.Errorf("Names = %q", got)
	}
	if got := Names("", "X"); len(got) != 0 {
		t.Errorf("short forms kept: %q", got)
	}
}

func TestApply(t *testing.T) {
	p := people()
	for _, tc := range []struct{ in, want string }{
		{"Mary Smith fell.", "[CLIENT] fell."},
		{"MARY  SMITH fell.", "[CLIENT] fell."},
		{"Mary's walker was broken.", "[CLIENT]'s walker was broken."},
		{"(Mary) said hi, Mary.", "([CLIENT]) said hi, [CLIENT]."},
		{"Rosemary visited.", "Rosemary visited."}, // part of a word
		{"Will Rose will call. Rose garden.", "[STAFF_1] will call. [STAFF_1] garden."},
		{"I will pick a rose.", "I will pick a rose."},                                 // lower case: ordinary words
		{"Tom Smith rang; Smith is her son.", "[FAMILY_1] rang; [CLIENT] is her son."}, // shared surname goes to the first person
		{"Call 0412 345 678 or tom@example.com.", "Call [ID_1] or [ID_2]."},
		{"Medicare 2123 45670 1, again 0412 345 678.", "Medicare [ID_3], again [ID_1]."},
		{"Fell on 26-11-2026 at 1030, BP 120/80.", "Fell on 26-11-2026 at 1030, BP 120/80."},
		{"Note says [STAFF_1] did it.", "Note says [ID_4] did it."},
	} {
		if got := p.Apply(tc.in).Text; got != tc.want {
			t.Errorf("Apply(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestLocate(t *testing.T) {
	p := people()
	orig := "Visited Mary at home.\nMary's  daughter said Mary Smith fell on Tuesday. Will Rose was told."
	d := p.Apply(orig)
	if !strings.Contains(d.Text, "[CLIENT]'s  daughter") {
		t.Fatalf("text %q", d.Text)
	}
	for _, tc := range []struct{ quote, want string }{
		{"[CLIENT]'s daughter said [CLIENT] fell on Tuesday.", "Mary's  daughter said Mary Smith fell on Tuesday."},
		{"[CLIENT]'s\ndaughter", "Mary's  daughter"}, // whitespace differs
		{"fell on Tuesday.", "fell on Tuesday."},
		{"Visited [CLIENT] at home.", "Visited Mary at home."},
		{"[STAFF_1] was told.", "Will Rose was told."},
		{"IENT] fell", "Mary Smith fell"}, // cut inside a token: takes the whole name
		{"[CLI", "Mary"},
	} {
		got, ok := d.Locate(tc.quote)
		if !ok || got != tc.want {
			t.Errorf("Locate(%q) = %q, %v; want %q", tc.quote, got, ok, tc.want)
		}
		if !strings.Contains(orig, got) {
			t.Errorf("Locate(%q) = %q is not in the original", tc.quote, got)
		}
	}
	for _, q := range []string{"", "  ", "Mary fell", "[CLIENT] fell on Wednesday."} {
		if got, ok := d.Locate(q); ok {
			t.Errorf("Locate(%q) = %q, want not found", q, got)
		}
	}
}

func TestRestore(t *testing.T) {
	p := people()
	d := p.Apply("Mary Smith fell in the bathroom. Will Rose helped her up. Call Tom on 0412 345 678.")
	for _, tc := range []struct{ in, want string }{
		// Quoted from the note: exactly as the original has it.
		{"[CLIENT] fell in the bathroom.", "Mary Smith fell in the bathroom."},
		// Written by the model: tokens become the name as first seen in the text.
		{"[CLIENT] fell; [STAFF_1] attended.", "Mary Smith fell; Will Rose attended."},
		{"Ring [FAMILY_1] on [ID_1].", "Ring Tom on 0412 345 678."},
		{"No names here.", "No names here."},
	} {
		got, err := p.Restore(tc.in, d)
		if err != nil || got != tc.want {
			t.Errorf("Restore(%q) = %q, %v; want %q", tc.in, got, err, tc.want)
		}
	}

	// A person not named in this text falls back to their first name form.
	p2 := people()
	d2 := p2.Apply("She fell.")
	if got, err := p2.Restore("[CLIENT] fell.", d2); err != nil || got != "Mary Smith fell." {
		t.Errorf("fallback: %q, %v", got, err)
	}

	// Tokens never issued are errors, not text for a practitioner.
	for _, in := range []string{"[FAMILY_2] rang.", "[ID_9]", "[CLIENT_1] fell.", "[PERSON] fell."} {
		if got, err := p.Restore(in, d); err == nil {
			t.Errorf("Restore(%q) = %q, want error", in, got)
		}
	}

	// Tokens are shared across texts for one note.
	ctx := p.Apply("Goal: Mary to walk to the shops with Tom.")
	if ctx.Text != "Goal: [CLIENT] to walk to the shops with [FAMILY_1]." {
		t.Errorf("context %q", ctx.Text)
	}
}

// Every stretch of the pseudonymised text maps back to a stretch of the
// original, so any quote the model can make is verbatim in the note.
func TestLocateAlwaysVerbatim(t *testing.T) {
	p := people()
	orig := "Mary Smith's son Tom (0412 345 678) said Mary fell. Will Rose: called tom@example.com."
	d := p.Apply(orig)
	words := strings.Fields(d.Text)
	for i := range words {
		for j := i + 1; j <= len(words); j++ {
			q := strings.Join(words[i:j], " ")
			got, ok := d.Locate(q)
			if !ok || !strings.Contains(orig, got) {
				t.Fatalf("Locate(%q) = %q, %v", q, got, ok)
			}
		}
	}
}

func TestRelativesSharingSurname(t *testing.T) {
	p := New([]Person{
		{Role: Client, Names: Names("Joan", "Whitaker")},
		{Role: Staff, Names: Names("David", "Alexander")},
	})
	for _, tc := range []struct{ in, want string }{
		{"Joan's daughter Susan Whitaker rang to say Joan tripped. Susan thinks the step needs a rail.",
			"[CLIENT]'s daughter [FAMILY_1] rang to say [CLIENT] tripped. Susan thinks the step needs a rail."},
		{"SUSAN  WHITAKER rang again, then Peter Whitaker.", "[FAMILY_1] rang again, then [FAMILY_2]."},
		{"Mrs Whitaker and Dr Whitaker.", "Mrs [CLIENT] and Dr [CLIENT]."}, // titles: the client
		{"Joan Mary Whitaker signed.", "[CLIENT] Mary [CLIENT] signed."},   // middle name: still the client
		{"Joan Whitaker said so.", "[CLIENT] said so."},
		{"Visited Whitaker at home.", "Visited [CLIENT] at home."}, // lower-case word before
		{"Jane Alexander called.", "Jane [STAFF_1] called."},       // only the client's surname
		{"Called Susan Whitakers.", "Called Susan Whitakers."},     // not the surname
		{"Susan Whitaker visited.", "[FAMILY_1] visited."},         // same relative, same token
	} {
		if got := p.Apply(tc.in).Text; got != tc.want {
			t.Errorf("Apply(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	// Evidence and payload text come back as the original names.
	d := p.Apply("Her daughter Susan Whitaker rang.")
	if got, ok := d.Locate("[FAMILY_1] rang."); !ok || got != "Susan Whitaker rang." {
		t.Errorf("Locate = %q, %v", got, ok)
	}
	if got, err := p.Restore("Ask [FAMILY_1] about the rail for [CLIENT]."); err != nil || got != "Ask Susan Whitaker about the rail for Joan." {
		t.Errorf("Restore = %q, %v", got, err)
	}

	// A family member Octopus already knows keeps their own token.
	known := New([]Person{
		{Role: Client, Names: Names("Mary", "Smith")},
		{Role: Family, Names: Names("Tom", "Smith")},
	})
	for range 20 { // ties between equal-length matches would show up as flakiness
		if got := known.Apply("Tom Smith rang, then Ann Smith.").Text; got != "[FAMILY_1] rang, then [FAMILY_2]." {
			t.Fatalf("got %q", got)
		}
	}
}

func TestFullNameForms(t *testing.T) {
	for in, want := range map[string]string{
		"Susan Whitaker (daughter)":        "Susan Whitaker|Susan|Whitaker",
		"Dr Anita Patel":                   "Anita Patel|Anita|Patel",
		"Dr. Patel":                        "Patel",
		"Anita Patel - 12 High St, Hobart": "Anita Patel|Anita|Patel",
		"Mary Ann van Dyke":                "Mary Ann van Dyke|Mary Ann van|Dyke",
		"Mr":                               "",
		"  ":                               "",
	} {
		if got := strings.Join(FullNameForms(in), "|"); got != want {
			t.Errorf("FullNameForms(%q) = %q, want %q", in, got, want)
		}
	}

	// A contact gets a CONTACT token, and comes back on restore.
	p := New([]Person{{Role: Client, Names: Names("Joan", "Whitaker")},
		{Role: Contact, Names: FullNameForms("Dr Anita Patel")}})
	d := p.Apply("GP: Dr Anita Patel. Patel to review.")
	if d.Text != "GP: Dr [CONTACT_1]. [CONTACT_1] to review." {
		t.Errorf("Apply = %q", d.Text)
	}
	if got, err := p.Restore("Ask [CONTACT_1]."); err != nil || got != "Ask Anita Patel." {
		t.Errorf("Restore = %q %v", got, err)
	}
}

func TestAddresses(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"She lives at 12 High Street, Penrith.", "She lives at [ADDRESS_1], Penrith."},
		{"Moved to unit 4/7 Banksia cres last week.", "Moved to [ADDRESS_1] last week."},
		{"Moved to 4/7 Banksia Cres. last week.", "Moved to [ADDRESS_1]. last week."},
		{"The GP is at 210-214 Great Western Hwy now.", "The GP is at [ADDRESS_1] now."},
		{"Her daughter is on Banksia Crescent.", "Her daughter is on [ADDRESS_1]."},
		{"Then Main Road was closed.", "Then [ADDRESS_1] was closed."},
		{"12 High Street and 12 High street again.", "[ADDRESS_1] and [ADDRESS_1] again."},
		{"Walked 2 blocks down the road.", "Walked 2 blocks down the road."},
		{"Steps: 3\nGarden Path Walk: fine", "Steps: 3\nGarden Path Walk: fine"}, // not across lines
		{"Lives with: Son\nRoad safety: good", "Lives with: Son\nRoad safety: good"},
		{"Mary Smith lives at 3 Smith Street.", "[CLIENT] lives at [ADDRESS_1]."}, // the address wins over the surname inside it
		// Not addresses:
		{"Gave 2 Panadol at 3pm, BP 120/80.", "Gave 2 Panadol at 3pm, BP 120/80."},
		{"Dr Patel rang about the fall on the main road.", "Dr Patel rang about the fall on the main road."},
		{"Took 2 Weeks off.", "Took 2 Weeks off."},
		{"She saw the Stroke Way of Life group.", "She saw the Stroke Way of Life group."}, // "Way" needs a number
	} {
		p := people()
		if got := p.Apply(tc.in).Text; got != tc.want {
			t.Errorf("Apply(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	p := people()
	d := p.Apply("Lives at 12 High Street. Fell at home.")
	if got, err := p.Restore("Fell at [ADDRESS_1]."); err != nil || got != "Fell at 12 High Street." {
		t.Errorf("Restore = %q, %v", got, err)
	}
	if got, ok := d.Locate("Lives at [ADDRESS_1]."); !ok || got != "Lives at 12 High Street." {
		t.Errorf("Locate = %q, %v", got, ok)
	}
}

func TestNotes(t *testing.T) {
	p := New([]Person{
		{Role: Client, Names: Names("Mary", "Smith")},
		{Role: Contact, Names: Names("Anita", "Patel"), Note: "the client's GP"},
		{Role: Contact, Names: Names("Susan", "Pike")},
	})
	notes := p.Notes()
	if len(notes) != 1 || notes["[CONTACT_1]"] != "the client's GP" {
		t.Errorf("notes %v", notes)
	}
}
