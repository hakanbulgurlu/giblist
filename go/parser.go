package main

import (
	"encoding/xml"
	"errors"
	"io"
	"strings"
	"time"
	"unicode"
)

type xmlUser struct {
	Identifier        string        `xml:"Identifier"`
	Title             string        `xml:"Title"`
	Type              string        `xml:"Type"`
	AccountType       string        `xml:"AccountType"`
	FirstCreationTime string        `xml:"FirstCreationTime"`
	Documents         []xmlDocument `xml:"Documents>Document"`
}

type xmlDocument struct {
	Type    string     `xml:"type,attr"`
	Aliases []xmlAlias `xml:"Alias"`
}

type xmlAlias struct {
	Names        []string `xml:"Name"`
	CreationTime string   `xml:"CreationTime"`
	DeletionTime string   `xml:"DeletionTime"`
}

// lowerTR Türkçe kurallarla küçültür: I→ı, İ→i.
func lowerTR(s string) string { return strings.ToLowerSpecial(unicode.TurkishCase, s) }

var timeLayouts = []string{"2006-01-02T15:04:05", time.RFC3339, "2006-01-02"}

// parseTime saat dilimini atıp duvar saatini korur.
func parseTime(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	for _, l := range timeLayouts {
		if t, err := time.Parse(l, s); err == nil {
			return time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), 0, time.UTC), true
		}
	}
	return time.Time{}, false
}

// parseUsers listeyi belleğe almadan User öğelerini tek tek işler.
func parseUsers(r io.Reader, handle func(xmlUser) error) (int, error) {
	dec := xml.NewDecoder(r)
	count := 0
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return count, nil
		}
		if err != nil {
			return count, err
		}
		start, ok := tok.(xml.StartElement)
		if !ok || start.Name.Local != "User" {
			continue
		}
		var u xmlUser
		if err := dec.DecodeElement(&u, &start); err != nil {
			return count, err
		}
		if err := handle(u); err != nil {
			return count, err
		}
		count++
	}
}
