# scripts

Repository automation, run through the `Makefile`. `leak-check.py` fails the build when a tracked file names anything on the hashed deny-list in `leak-denylist.txt`; see [docs/dev/conventions.md](../docs/dev/conventions.md#leak-check). `go-licences.sh` collects the licence texts of Go and of the modules in the binary, for the release archives and the image, and adds the texts in [go-licences/](go-licences/README.md).
