#!/usr/bin/env python3
"""Store native libraries uncompressed at 16 KB boundaries in the APK.

This lets Android map the libraries from the ZIP archive. Aligning the
archive alone leaves compressed entries compressed. Sign the result
before installing it.
"""
import shutil
import struct
import sys
import zipfile

PAGE = 16 * 1024


def repack(src_path, dst_path):
    src = zipfile.ZipFile(src_path)
    stored = 0
    with zipfile.ZipFile(dst_path, "w") as out:
        for info in src.infolist():
            base = info.filename.rsplit("/", 1)[-1]
            # Drop the old signatures because repacking invalidates them.
            if info.filename.startswith("META-INF/") and (
                base == "MANIFEST.MF"
                or base.endswith(".SF")
                or base.endswith(".RSA")
                or base.endswith(".DSA")
                or base.endswith(".EC")
            ):
                continue

            data = src.read(info.filename)
            zi = zipfile.ZipInfo(info.filename, date_time=info.date_time)
            zi.external_attr = info.external_attr
            zi.create_system = info.create_system

            if info.filename.endswith(".so"):
                zi.compress_type = zipfile.ZIP_STORED
                # Pad the header so library data starts on a page boundary.
                header = out.fp.tell() + 30 + len(zi.filename.encode())
                zi.extra = b"\0" * ((-header) % PAGE)
                stored += 1
            else:
                zi.compress_type = info.compress_type

            out.writestr(zi, data)

    if stored == 0:
        print("repack: no native libraries found", file=sys.stderr)
        return 1
    print(f"repack: {stored} native libs stored and {PAGE}-aligned")
    return 0


if __name__ == "__main__":
    sys.exit(repack(sys.argv[1], sys.argv[2]))
