// Package sdk embeds the browser tracker so the server binary can serve it.
package sdk

import _ "embed"

//go:embed tracker/tracker.js
var Tracker []byte
