package engine

import "testing"

func TestLanguageCode(t *testing.T) {
	for in, want := range map[string]string{
		"ro": "ro", "RO": "ro", "romanian": "ro", "Romanian": "ro", "Haitian Creole": "ht",
		"yue": "yue", "en": "en", "auto": "auto", "Auto": "auto",
	} {
		if got, ok := languageCode(in); got != want || !ok {
			t.Errorf("%q gives %q, %v, want %q", in, got, ok, want)
		}
		if !ValidLanguage(in) {
			t.Errorf("%q isn't valid", in)
		}
	}
	for _, in := range []string{"", "xx", "ro-RO", " ro", "unknown"} {
		if got, ok := languageCode(in); got != in || ok {
			t.Errorf("%q gives %q, %v, want it back unchanged", in, got, ok)
		}
		if ValidLanguage(in) {
			t.Errorf("%q is valid", in)
		}
	}
}

func TestLanguageTable(t *testing.T) {
	if len(languages) != 100 { // whisper.cpp v1.9.6 has ids 0 to 99
		t.Errorf("%d languages, want 100", len(languages))
	}
	if len(codes) != len(languages) {
		t.Errorf("%d names for %d languages", len(codes), len(languages))
	}
}
