"""Regenerate the embedded offline lookup with Python 3 and the two pinned ip2region XDB files."""
import hashlib
from pathlib import Path
import struct
import sys
import zlib

# https://github.com/lionsoul2014/ip2region/tree/e31db9f94e883f7c3e6bfa1da5215a7e002d0704/data
DIGESTS = {
    4: '6521281ff8f6a9c03559cf8b140fc7d7e884e1d56fb439cc3e32dc533c8aea4e',
    6: 'ff19d609aed160428dc1070af2a9bcd1ddefbb2e74704086f6da701e4ef586f4',
}


def build(src, version):
    raw = (src / f'ip2region_v{version}.xdb').read_bytes()
    if hashlib.sha256(raw).hexdigest() != DIGESTS[version]:
        raise ValueError('Unexpected ip2region input')
    start, end = struct.unpack_from('<II', raw, 8)
    n = 4 if version == 4 else 16
    order = 'little' if n == 4 else 'big'
    index, data, block = bytearray(), bytearray(), bytearray()
    previous, expected = None, None
    for pos in range(start, end + 1, n * 2 + 6):
        lo = int.from_bytes(raw[pos:pos+n], order)
        hi = int.from_bytes(raw[pos+n:pos+2*n], order)
        if (expected is not None and lo != expected) or hi < lo:
            raise ValueError('Discontinuous address index')
        expected = hi + 1
        size, off = struct.unpack_from('<HI', raw, pos + 2*n)
        region = raw[off:off+size]
        if region == previous:
            continue
        previous = region
        if region.count(b'|') != 4 or b'\0' in region:
            raise ValueError('Invalid labels')
        entry = lo.to_bytes(n, 'big') + region + b'\0'
        if len(block) + len(entry) > 16384:
            data.extend(zlib.compress(block, 9))
            block.clear()
        if not block:
            index.extend(entry[:n] + struct.pack('>I', len(data)))
        block.extend(entry)
    if expected != 1 << (8*n):
        raise ValueError('Incomplete final range')
    data.extend(zlib.compress(block, 9))
    dst = Path(__file__).resolve().parents[1] / 'internal' / 'nodegeo' / f'v{version}.bin'
    dst.write_bytes(struct.pack('>I', len(index)) + index + data)
    print(dst.name, dst.stat().st_size)


if __name__ == '__main__':
    for family in DIGESTS:
        build(Path(sys.argv[1]), family)
