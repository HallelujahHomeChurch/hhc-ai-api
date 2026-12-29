"""Local C renderer for the reviewed Ghostscript PCL XL dialect only."""
from hashlib import sha256
from pathlib import Path
import subprocess
import sys

GS = Path("/usr/bin/gs")
UEL = b"\x1b%-12345X"
ENTER = b"@PJL ENTER LANGUAGE=PCLXL\r\n"
START = UEL + b"@PJL SET RENDERMODE=COLOR\n@PJL SET RESOLUTION=600\n@PJL ENTER LANGUAGE = PCLXL\n"
END = b"@PJL EOJ\r\n" + UEL
# No device profile until an independently verified fixed-tray driver capture
# and no-switch acceptance. Windows RawKind is not an XL MediaSource.
TRAY = None


def require(ok):
    if not ok:
        raise ValueError("unsupported print profile")


def header(tray):
    source, settings = tray
    require(2 <= source <= 255)
    common = ("RESOLUTION=600", "DUPLEX=ON", "BINDING=SHORTEDGE", "RENDERMODE=COLOR",
              "OUTBIN=BOOKLETTRAY", "FINISH=ON", "STAPLE=NONE", "PUNCH=NONE",
              'JOBATTR="@FOLD=BIFOLDMULTIINSIDE"', "COPIES=1", "QTY=1",
              'JOBATTR="@BKLT=OFF"', "MEDIACOLOR=WHITE")
    fields = common + settings
    keys = [f.removeprefix('JOBATTR="@').split("=")[0] for f in fields]
    require(len(keys) == len(set(keys)) and "PAPERDIRECTION=SEF" in settings)
    require(all("\n" not in f and "\r" not in f for f in fields))
    return UEL + b"@PJL JOB MODE=PRINTER\r\n" + b"".join(
        b"@PJL SET " + f.encode("ascii") + b"\r\n" for f in fields) + ENTER


def pages(body, source):
    """Walk XL data tags, skipping font/image payloads rather than matching their bytes."""
    require(body.startswith(b") HP-PCL XL;1;1;") and body.endswith(b"IB") and UEL not in body)
    pos = body.index(b"\n") + 1
    boundary = pos
    offsets = []
    opened = False
    sizes = (1, 2, 4, 2, 4, 4)
    while pos < len(body):
        tag = body[pos]
        pos += 1
        if 0xc0 <= tag <= 0xc5 or 0xd0 <= tag <= 0xd5 or 0xe0 <= tag <= 0xe5:
            pos += sizes[tag & 7] * {12: 1, 13: 2, 14: 4}[tag >> 4]
        elif 0xc8 <= tag <= 0xcd:
            size = {0xc0: 1, 0xc1: 2}[body[pos]]
            pos += 1
            pos += size + sizes[tag & 7] * int.from_bytes(body[pos:pos+size], "little")
        elif tag in (0xf8, 0xf9):
            pos += tag - 0xf7
        elif tag in (0xfa, 0xfb):
            size = 4 if tag == 0xfa else 1
            pos += size + int.from_bytes(body[pos:pos+size], "little")
        else:
            require(0x41 <= tag <= 0xbf)
            if tag == 0x43:
                require(not opened and len(offsets) < 4)
                expected = b"".join(bytes((0xc0, value, 0xf8, key)) for key, value in (
                    (40, 0), (37, 5), (38, source), (53, 0), (54, len(offsets) % 2)))
                require(body[boundary:pos-1] == expected)
                offsets.append(boundary + 9)
                opened = True
            elif tag == 0x44:
                require(opened and body[boundary:pos-1] == b"\xc1\x01\x00\xf8\x31")
                opened = False
            boundary = pos
    require(pos == len(body) and not opened and len(offsets) == 4)
    return offsets


def validate(raw, tray):
    prefix = header(tray)
    require(len(raw) <= 32 << 20 and raw.startswith(prefix) and raw.endswith(END))
    pages(raw[len(prefix):-len(END)], tray[0])


def render(pdf, tray):
    prefix = header(tray)
    raw = subprocess.run([str(GS), "-q", "-dSAFER", "-dBATCH", "-dNOPAUSE", "-sDEVICE=pxlcolor",
                          "-r600", "-sPAPERSIZE=a3", "-dFIXEDMEDIA", "-dPDFFitPage", "-dDuplex",
                          "-dTumble", "-sOutputFile=-", "-"], input=pdf, check=True,
                         stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, timeout=8, env={}).stdout
    require(raw.startswith(START) and raw.endswith(UEL))
    body = bytearray(raw[len(START):-len(UEL)])
    for offset in pages(body, 1):
        body[offset] = tray[0]
    result = prefix + body + END
    validate(result, tray)
    return result


def profile(device):
    require(TRAY is not None)
    version = subprocess.check_output([str(GS), "--version"], timeout=2, env={}).strip()
    require(version == b"10.02.1")
    return sha256(device.packed + version + sha256(GS.read_bytes()).digest() +
                  sha256(Path(__file__).read_bytes()).digest()).hexdigest()


if __name__ == "__main__":
    require(TRAY is not None)
    sys.stdout.buffer.write(render(sys.stdin.buffer.read(8 << 20), TRAY))
