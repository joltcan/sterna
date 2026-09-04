// The module path is the repository, so the packages that exist to be imported
// by independent implementations -- wire and phy, which CLAUDE.md calls public
// API commitments -- can actually be imported. It was `sterna` while the tree
// was local-only, which meant nothing outside this checkout could reference
// the very surfaces the project promises to keep stable.
module github.com/joltcan/sterna

go 1.23
