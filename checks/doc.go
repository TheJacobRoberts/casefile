// Package checks holds repository-wide tests that catch, mechanically, mistakes
// reviews kept finding by hand: tests that share broker names, lint exclusions
// that hide files, and private or conversational text in tracked files. They
// run in `make test` (and so `make verify`); none needs Docker.
package checks
