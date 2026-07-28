// Module path is intentionally short and local-only for now.
// When the public repo is created, rename in one step:
//   go mod edit -module github.com/<owner>/tern && \
//     grep -rl '"tern/' --include='*.go' . | xargs sed -i '' 's|"tern/|"github.com/<owner>/tern/|g'
module tern

go 1.22
