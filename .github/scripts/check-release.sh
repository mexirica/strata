#!/usr/bin/env bash
set -euo pipefail

artifact_path() {
  jq -er --arg type "$1" --arg arch "$2" '
    [.[] | select(.type == $type and .goos == "linux" and .goarch == $arch)]
    | if length == 1 then .[0].path else error("expected exactly one release artifact") end
  ' dist/artifacts.json
}

tag=$(jq -er '.tag' dist/metadata.json)
for arch in amd64 arm64; do
  binary=$(artifact_path Binary "$arch")
  archive=$(artifact_path Archive "$arch")
  package=$(artifact_path 'Linux Package' "$arch")

  go version -m -json "$binary" | jq -e --arg arch "$arch" --arg tag "$tag" '
    .Path == "github.com/mexirica/strata/cmd/strata"
    and ([.Settings[] | select(.Key == "GOOS") | .Value] == ["linux"])
    and ([.Settings[] | select(.Key == "GOARCH") | .Value] == [$arch])
    and ([.Settings[] | select(.Key == "CGO_ENABLED") | .Value] == ["0"])
    and any(.Settings[]; .Key == "-ldflags" and ((.Value | split(" ") | index("github.com/mexirica/strata/internal/buildinfo.Version=" + $tag)) != null))
  '
  tar -xOf "$archive" strata | cmp - "$binary"
  test "$(dpkg-deb -f "$package" Package)" = strata
  test "$(dpkg-deb -f "$package" Architecture)" = "$arch"
  dpkg-deb --fsys-tarfile "$package" | tar -xOf - ./usr/bin/strata | cmp - "$binary"
  printf 'Verified Linux %s binary, archive, package, and version %s\n' "$arch" "$tag"
done
