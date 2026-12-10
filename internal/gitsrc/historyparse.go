package gitsrc

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// LogRecord contains the commit metadata emitted by git log.
type LogRecord struct {
	OID, Author string
	AuthorTime  time.Time
	Parents     []string
	Subject     string
}

// ParseLogRecords parses git log -z --format=%H%x00%an%x00%at%x00%P%x00%s.
func ParseLogRecords(b []byte) ([]LogRecord, error) {
	records := []LogRecord{}
	// Verified with git: %x00 separates fields, and -z adds one NUL after
	// every subject, including the last. There are no separator newlines.
	rest := string(b)
	for index := 1; rest != ""; index++ {
		var fields [5]string
		for i := range fields {
			var found bool
			fields[i], rest, found = strings.Cut(rest, "\x00")
			if !found {
				return nil, fmt.Errorf("record %d: truncated input", index)
			}
		}

		oid, author, timestamp, parentList, subject := fields[0], fields[1], fields[2], fields[3], fields[4]
		if !validHistoryOID(oid) {
			return nil, fmt.Errorf("record %d: bad OID %q", index, oid)
		}
		seconds, err := strconv.ParseInt(timestamp, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("record %d: bad timestamp %q: %w", index, timestamp, err)
		}
		var parents []string
		if parentList != "" {
			parents = strings.Split(parentList, " ")
			for _, parent := range parents {
				if !validHistoryOID(parent) {
					return nil, fmt.Errorf("record %d: bad parent OID %q", index, parent)
				}
			}
		}
		records = append(records, LogRecord{
			OID: oid, Author: author, AuthorTime: time.Unix(seconds, 0).UTC(),
			Parents: parents, Subject: subject,
		})
	}
	return records, nil
}

// ParseRevList parses one commit OID per line from git rev-list.
func ParseRevList(b []byte) ([]string, error) {
	if len(b) == 0 {
		return []string{}, nil
	}
	oids := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	for i, oid := range oids {
		if !validHistoryOID(oid) {
			return nil, fmt.Errorf("line %d: bad OID %q", i+1, oid)
		}
	}
	return oids, nil
}

func validHistoryOID(oid string) bool {
	if len(oid) != 40 && len(oid) != 64 {
		return false
	}
	for _, c := range oid {
		if !(c >= '0' && c <= '9') && !(c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}
