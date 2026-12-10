package gitsrc

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestParseLogRecordsFixtures(t *testing.T) {
	stamp := time.Unix(1767225600, 0).UTC()
	root := LogRecord{
		OID: "971e6abc777a4fc12fb5345e4ffcd54895551e5b", Author: "Root Author",
		AuthorTime: stamp, Subject: "root commit",
	}
	linear := LogRecord{
		OID: "5632a45ff4a72affc498266532c445f763d1fe53", AuthorTime: stamp,
		Parents: []string{root.OID}, Subject: "Unicode café\twith spaces",
	}
	side := LogRecord{
		OID: "0daff30f9a425f46bf7f41611973978170e4e6ae", Author: "Side Author",
		AuthorTime: stamp, Parents: []string{root.OID},
	}
	merge := LogRecord{
		OID: "772a1ea00e52f54f2181a234e46e308bd5466445", Author: "Merge Author",
		AuthorTime: stamp, Parents: []string{linear.OID, side.OID}, Subject: "merge subject",
	}
	for _, tt := range []struct {
		file string
		want []LogRecord
	}{
		{"history_linear.z", []LogRecord{linear, root}},
		{"history_merge.z", []LogRecord{merge, side}},
		{"history_single.z", []LogRecord{root}},
	} {
		t.Run(tt.file, func(t *testing.T) {
			input, err := os.ReadFile(filepath.Join("testdata", tt.file))
			if err != nil {
				t.Fatal(err)
			}
			got, err := ParseLogRecords(input)
			if err != nil || !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("got %+v, %v; want %+v", got, err, tt.want)
			}
		})
	}
}

func TestParseLogRecords(t *testing.T) {
	oid := strings.Repeat("a", 64)
	parent := strings.Repeat("b", 64)
	record := oid + "\x00Author\x001\x00" + parent + "\x00subject\x00"
	for _, tt := range []struct {
		name, input string
		want        []LogRecord
		wantError   string
	}{
		{name: "empty", want: []LogRecord{}},
		{name: "sha256", input: record, want: []LogRecord{{
			OID: oid, Author: "Author", AuthorTime: time.Unix(1, 0).UTC(),
			Parents: []string{parent}, Subject: "subject",
		}}},
		{name: "truncated second record", input: record + strings.TrimSuffix(record, "\x00"), wantError: "record 2: truncated"},
		{name: "garbage", input: "garbage", wantError: "record 1: truncated"},
		{name: "bad OID", input: "garbage" + record[64:], wantError: "record 1: bad OID"},
		{name: "bad timestamp", input: strings.Replace(record, "\x001\x00", "\x00now\x00", 1), wantError: "record 1: bad timestamp"},
		{name: "bad parent", input: strings.Replace(record, parent, "bad", 1), wantError: "record 1: bad parent OID"},
		{name: "double parent space", input: strings.Replace(record, parent, parent+"  "+oid, 1), wantError: "record 1: bad parent OID"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseLogRecords([]byte(tt.input))
			if tt.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantError) {
					t.Fatalf("error = %v; want %q", err, tt.wantError)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("got %+v, %v; want %+v", got, err, tt.want)
			}
		})
	}
}

func TestParseRevList(t *testing.T) {
	sha1 := strings.Repeat("a", 40)
	sha256 := strings.Repeat("b", 64)
	for _, tt := range []struct {
		name, input string
		want        []string
		wantError   string
	}{
		{name: "empty", want: []string{}},
		{name: "trailing newline", input: sha1 + "\n" + sha256 + "\n", want: []string{sha1, sha256}},
		{name: "no trailing newline", input: sha1, want: []string{sha1}},
		{name: "blank middle line", input: sha1 + "\n\n" + sha256, wantError: "line 2: bad OID"},
		{name: "extra trailing newline", input: sha1 + "\n\n", wantError: "line 2: bad OID"},
		{name: "blank only", input: "\n", wantError: "line 1: bad OID"},
		{name: "non-hex", input: strings.Repeat("g", 40), wantError: "line 1: bad OID"},
		{name: "uppercase", input: strings.ToUpper(sha1), wantError: "line 1: bad OID"},
		{name: "short", input: sha1[:39], wantError: "line 1: bad OID"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseRevList([]byte(tt.input))
			if tt.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantError) {
					t.Fatalf("error = %v; want %q", err, tt.wantError)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("got %v, %v; want %v", got, err, tt.want)
			}
		})
	}
}
