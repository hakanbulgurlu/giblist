package main

import (
	"strings"
	"testing"
)

func TestLowerTR(t *testing.T) {
	for in, want := range map[string]string{"IŞIK": "ışık", "İSTANBUL": "istanbul", "ÇAĞRI ÖZÜ": "çağrı özü"} {
		if got := lowerTR(in); got != want {
			t.Errorf("lowerTR(%q)=%q, beklenen %q", in, got, want)
		}
	}
}

func TestLikePattern(t *testing.T) {
	if got := likePattern(`a%_\`); got != `%a\%\_\\%` {
		t.Errorf("likePattern=%q", got)
	}
}

func TestParseUsers(t *testing.T) {
	const x = `<UserList><User><Identifier>1234567890</Identifier><Title>ÖRNEK</Title>
	<FirstCreationTime>2021-03-09T15:36:56</FirstCreationTime><Documents><Document type="Invoice">
	<Alias><Name>urn:a</Name><Name>urn:b</Name><CreationTime>2021-03-09T15:36:56</CreationTime></Alias>
	<Alias><Name>urn:c</Name><DeletionTime>2022-01-01T00:00:00</DeletionTime></Alias>
	</Document></Documents></User></UserList>`
	var got xmlUser
	n, err := parseUsers(strings.NewReader(x), func(u xmlUser) error { got = u; return nil })
	if err != nil || n != 1 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	al := got.Documents[0].Aliases
	if got.Identifier != "1234567890" || len(al) != 2 || len(al[0].Names) != 2 || al[1].DeletionTime == "" {
		t.Errorf("beklenmeyen: %+v", got)
	}
	if _, err := parseUsers(strings.NewReader(x[:200]), func(xmlUser) error { return nil }); err == nil {
		t.Error("kesik XML hata vermeli")
	}
}
