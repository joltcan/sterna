// Module path is intentionally short and local-only for now.
// When the public repo is created, rename in one step:
//   go mod edit -module github.com/<owner>/sterna && \
//     grep -rl '"sterna/' --include='*.go' . | xargs sed -i '' 's|"sterna/|"github.com/<owner>/sterna/|g'
module sterna

go 1.22
