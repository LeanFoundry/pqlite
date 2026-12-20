//go:build pqlite_regress

package server

import _ "github.com/LeanFoundry/pqlite/internal/regressshim" // regress.so of the regression suite, for programs that embed the server
