//go:build !unix

package gitsrc

// openNoWait has no portable equivalent here; contentID still hashes only
// the regular file it listed.
const openNoWait = 0
