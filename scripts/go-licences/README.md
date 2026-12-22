# Extra licence texts

For code that a linked Go module ports or copies without shipping its licence. `go-licences.sh` copies each file into
the folder of the module whose path its folder names here, and fails when that module is no longer linked.

| File | For | From |
| --- | --- | --- |
| `github.com/thesyncim/gopus/COPYING.libopus` | gopus ports parts of libopus | `COPYING` of opus 1.6.1, https://downloads.xiph.org/releases/opus/opus-1.6.1.tar.gz |
| `github.com/danielgtaylor/huma/v2/LICENSE.json2yaml` | huma's `yaml` package is copied from json2yaml | `LICENSE` of json2yaml v0.1.5, https://github.com/itchyny/json2yaml |
