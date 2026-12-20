// Package regressshim is regress.so of the PostgreSQL regression suite in Go: the functions that
// test_setup.sql and other tests bind with CREATE FUNCTION ... LANGUAGE C, registered by
// pgfunc.RegisterC under the library "regress". Only a build with the tag pqlite_regress has them
// (shim.go); cmd/pqlite imports the package in that build.
package regressshim
