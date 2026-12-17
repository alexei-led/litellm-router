`go test ./...` fails. Fix `MakeClosures` in `closures.go` so each returned
function returns its own index. Keep the signature and the module's Go
version.
