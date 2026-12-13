#!/bin/bash
set -euo pipefail
cd /
bins=(usr/bin/{python3,dash,sh,cat,echo,sleep,dd,ls,stat,df,rm,dirname,mkdir,sha256sum,wc,sync,truncate,head,tail,fallocate,env} usr/sbin/ldconfig)
gl=(usr/lib/x86_64-linux-gnu/{libEGL.so.1,libGL.so.1,libGLESv2.so.2,libXext.so.6,libpthread.so.0,libdl.so.2,librt.so.1,libstdc++.so.6,libgcc_s.so.1})
for f in "${bins[@]}" "${gl[@]}"; do test -f "$f" || { echo "missing $f"; exit 1; }; done
driver_bins=()
if test -x usr/bin/nvidia-smi; then
    driver_bins=(usr/bin/nvidia-smi usr/lib/x86_64-linux-gnu/libEGL_nvidia.so.*)
fi
mapfile -t libs < <(ldd "${bins[@]}" "${gl[@]}" "${driver_bins[@]}" usr/lib/python3.12/lib-dynload/*.so 2>/dev/null |
    awk '$2=="=>" && $3~/^\// {print $3}' | sed 's|^/lib/|usr/lib/|' | sort -u)
stage=$(mktemp -d /run/snx-python.XXXXXX)
trap 'rm -rf -- "$stage"' EXIT
mkdir -p "$stage"/{etc,run,tmp,root,dev,proc,sys,var/tmp,usr/lib64}
chmod 1777 "$stage"/{tmp,var/tmp}
chmod 755 "$stage"
cp --parents -rL "${bins[@]}" "${gl[@]}" "${libs[@]}" usr/lib64/ld-linux-x86-64.so.2 \
  usr/lib/python3.12 etc/ssl/certs/ca-certificates.crt etc/{os-release,ld.so.conf,ld.so.conf.d,nsswitch.conf} "$stage"
for d in bin sbin lib lib64; do ln -s usr/"$d" "$stage/$d"; done
echo 'root:x:0:0:root:/root:/bin/sh' > "$stage/etc/passwd"
echo 'root:x:0:' > "$stage/etc/group"
tar -C "$stage" -cf - . | docker import -c 'CMD ["python3"]' - snx-python:local
docker run --rm --network host snx-python:local python3 -c 'import socket, ssl, ctypes, http.server, hashlib; print(ssl.OPENSSL_VERSION)'
