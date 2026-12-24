// Package server runs the server and its administrative CLI from a main package of one's own, which can compile
// plugins in: see package plugin.
package server

import (
	"github.com/nkopylov/hindsight-go-port/internal/admincli"
	"github.com/nkopylov/hindsight-go-port/internal/apiserver"
)

// Main is the hindsight-api command. It does not return.
func Main() { apiserver.Main() }

// AdminMain is the hindsight-admin command. It does not return.
func AdminMain() { admincli.Main() }
