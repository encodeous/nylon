#!/bin/sh
# usage: build.sh <linux binary> <tag> <goarch>
# writes nylon-linux-<deb arch>.deb to the current directory

set -eu

version=$(echo "${2#v}" | tr - '~')
arch=$3
[ "$arch" = 386 ] && arch=i386

src=$(dirname "$0")
root=$(mktemp -d)
trap 'rm -rf "$root"' EXIT
chmod 0755 "$root"

install -Dm0755 "$1" "$root/usr/bin/nylon"
install -Dm0644 "$src/nylon.service" "$root/usr/lib/systemd/system/nylon.service"
install -Dm0644 "$src/../../LICENSE" "$root/usr/share/doc/nylon-wg/copyright"
install -dm0700 "$root/etc/nylon"
install -Dm0755 -t "$root/DEBIAN" "$src/postinst" "$src/prerm" "$src/postrm"
cat >"$root/DEBIAN/control" <<EOF
Package: nylon-wg
Version: $version
Architecture: $arch
Maintainer: Adam Chen <encodeous7@gmail.com>
Depends: iproute2
Section: net
Priority: optional
Homepage: https://nylon.jq.ax
Description: self-healing WireGuard mesh that routes around failures
 Nylon runs the Babel routing protocol over WireGuard and uses measured
 latency as the routing metric.
EOF

dpkg-deb -Zxz --root-owner-group --build "$root" "nylon-linux-$arch.deb"
