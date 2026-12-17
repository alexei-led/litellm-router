`join_args.sh` prints each argument on its own line.
`tests/run.sh` fails for arguments that contain spaces or glob characters.

Fix the script so it prints the arguments verbatim, one per line. Keep it POSIX `sh`.
