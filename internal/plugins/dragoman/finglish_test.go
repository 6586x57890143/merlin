package dragoman

import (
	"strings"
	"testing"
)

// One word, however it was typed.
func TestPersianIsReadBySound(t *testing.T) {
	for _, spellings := range []string{
		"kheili kheyli kheyly xeili xeyli", "mikham mikhaam mixam", "khoob khub xub khoub", "injoori injuri", "cheghadr cheqadr",
		"nemidonam nemidoonam nemidunam nemidanam", "hameh hame", "goft goftam goftan nagoft", "madaret madaram madaresh",
		"doostam dostam dustam", "nemifahmam mifahmi befahmam fahmidam", "gorosname goroosnameh", "khunamoon khonamun",
	} {
		for w := range strings.FieldsSeq(spellings) {
			if !persian(w) {
				t.Errorf("%q is not read as Persian", w)
			}
		}
	}
}

func TestShortPersianIsNoticed(t *testing.T) {
	for _, s := range []string{
		"kojayi", "chi shode", "chi migi", "man nemifahmam", "in chie", "khaste nabashi", "damet garm", "bezar bebinam", "key miai",
		"shab bekheir", "khafe sho", "hanooz bidari", "are dige", "eyval", "age betunam miam", "farsi baladi", "xeili khaste am",
		"to divooneyi bro", "game bazi konim", "narahat nabash",
	} {
		if gauge(s, "") == none {
			t.Errorf("%q would be missed", s)
		}
		if got := leaning(s); got != "fa" {
			t.Errorf("leaning(%q) = %q", s, got)
		}
	}
	if gauge("kheili khaste am nemitunam biam emshab", "") != strong {
		t.Error("plain Persian is not strong")
	}
}

// English that borrows from Persian, or only looks like it.
func TestPersianInEnglishCostsNothing(t *testing.T) {
	for _, s := range []string{
		"salam bro", "salam everyone", "eid mubarak", "happy nowruz everyone", "man are you in on this", "my man is too bad", "Shah Rukh Khan",
		"is dadash your brother", "he's from tehran", "persian food like ghormeh sabzi is so good", "what does nemidonam mean", "Reza is on his way",
		"Yanni wasn't here", "Ziri sang",
	} {
		if gauge(s, "") != none {
			t.Errorf("%q would be sent to a model", s)
		}
	}
}

// The hint goes only with what reads as Persian: a wrong one misleads.
func TestOtherLanguagesAreNotPersian(t *testing.T) {
	for _, s := range notEnglish[3:] {
		if leaning(s) == "fa" {
			t.Errorf("%q reads as Persian", s)
		}
	}
	for line := range strings.Lines(commonWords) {
		lang, list, _ := strings.Cut(line, " ")
		words, hits := 0, 0
		for w := range strings.FieldsSeq(list) {
			words++
			if !known(w) && persian(w) {
				hits++
			}
		}
		if hits*12 > words {
			t.Errorf("%d of the %d commonest words of %s read as Persian", hits, words, lang)
		}
	}
}
