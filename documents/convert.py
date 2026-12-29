"""Fixed document transformations. Neither user nor model code is evaluated."""
import base64
import csv
import ctypes
import io
import json
import math
import resource
import sys
import zipfile


def restrict():
    resource.setrlimit(resource.RLIMIT_AS, (480 << 20, 480 << 20))
    resource.setrlimit(resource.RLIMIT_CPU, (10, 10))
    resource.setrlimit(resource.RLIMIT_FSIZE, (0, 0))
    resource.setrlimit(resource.RLIMIT_CORE, (0, 0))
    # Linux libseccomp. Refuse to start a conversion without the filter.
    lib = ctypes.CDLL("libseccomp.so.2")
    lib.seccomp_init.restype = ctypes.c_void_p
    # Deny by default (EPERM). The worker only needs anonymous memory,
    # inherited stdin/stdout and runtime bookkeeping. In particular it may
    # not open /proc, issue network calls or start subprocesses.
    ctx = ctypes.c_void_p(lib.seccomp_init(0x00050001))
    if not ctx.value:
        raise RuntimeError()
    for name in ("read", "write", "close", "lseek", "fstat", "brk", "mmap",
                 "munmap", "mremap", "madvise", "futex", "getrandom",
                 "clock_gettime", "getpid", "gettid", "rt_sigaction",
                 "rt_sigprocmask", "rt_sigreturn", "exit", "exit_group"):
        nr = lib.seccomp_syscall_resolve_name(name.encode())
        if nr < 0 or lib.seccomp_rule_add(ctx, 0x7fff0000, nr, 0):
            raise RuntimeError()
    if lib.seccomp_load(ctx):
        raise RuntimeError()


def check(ok):
    if not ok:
        raise ValueError("unsupported or oversized document")


def office(raw, kind):
    from defusedxml import ElementTree
    root = {"docx": "word/document.xml", "pptx": "ppt/presentation.xml",
            "xlsx": "xl/workbook.xml"}[kind]
    with zipfile.ZipFile(io.BytesIO(raw)) as z:
        names = z.namelist()
        check(root in names and len(names) == len(set(n.casefold() for n in names)) <= 768)
        check(all(not f.flag_bits & 1 for f in z.infolist()))
        check(sum(f.file_size for f in z.infolist()) <= 32 << 20)
        for name in names:
            key = name.lower()
            check(".." not in key and not key.startswith("/") and "\\" not in key)
            check(not any(s in key for s in ("activex", "embeddings/", "externallinks/", "vbaproject")))
            check(not key.endswith(".bin") or "/printersettings/printersettings" in key)
            if key.endswith((".rels", ".xml")):
                data = z.read(name)
                check(b"macroenabled" not in data.lower())
                tree = ElementTree.fromstring(data, forbid_dtd=True)
                if key.endswith(".rels"):
                    for rel in tree:
                        check(rel.get("TargetMode", "Internal") == "Internal")
                        target = rel.get("Target", "").strip()
                        check(target and ":" not in target and not target.startswith("//")
                              and "\\" not in target)


def table(rows):
    out = io.StringIO()
    writer = csv.writer(out)
    sums = {}
    for index, row in enumerate(rows):
        check(index < 5000 and len(row) <= 100)
        writer.writerow(["" if v is None else str(v) for v in row])
        check(out.tell() <= 100000)
        for col, value in enumerate(row):
            try:
                x = float(value)
            except (ValueError, TypeError):
                continue
            if math.isfinite(x):
                count, total = sums.get(col, (0, 0))
                sums[col] = (count + 1, total + x)
    return out.getvalue() + "".join(
        f"第 {col+1} 欄共 {n} 個數字，合計 {total:.12g}，平均 {total/n:.12g}\n"
        for col, (n, total) in sums.items())


def print_pdf(raw, plain):
    """Preflight a four-face proof or impose eight A4 pages. No driver or spooler."""
    from pypdf import PdfReader, PdfWriter
    check(raw.startswith(b"%PDF-"))
    doc = PdfReader(io.BytesIO(raw), strict=True)
    check(not doc.is_encrypted)
    check(1 <= len(doc.pages) <= 80 if plain else len(doc.pages) in (4, 8))
    check(not {"/OpenAction", "/AA", "/Names", "/AcroForm"} & doc.root_object.keys())
    imposed = not plain and len(doc.pages) == 4
    width, height = (420 if imposed else 210) * 72 / 25.4, 297 * 72 / 25.4

    def embedded(resources, depth=0):
        check(depth < 12)
        for font in resources.get("/Font", {}).values():
            font = font.get_object()
            for face in font.get("/DescendantFonts", [font]):
                descriptor = face.get_object()["/FontDescriptor"]
                check(any(k in descriptor and descriptor[k].get_data() for k in ("/FontFile", "/FontFile2", "/FontFile3")))
        for ref in resources.get("/XObject", {}).values():
            obj = ref.get_object()
            if obj["/Subtype"] == "/Form":
                embedded(obj.get("/Resources", {}), depth + 1)

    for page in doc.pages:
        check(not page.rotation and page.user_unit == 1 and not page.get("/Annots") and "/AA" not in page)
        box = page.mediabox
        check(page.cropbox == box == page.trimbox and box.left == box.bottom == 0)
        check(abs(box.width - width) < 1 and abs(box.height - height) < 1)
        embedded(page["/Resources"])
        text = page.extract_text()
        check(text.strip() and not any(c in text for c in ("\ufffd", "\x00")))
    if plain:
        return {"kind": "a4", "text": str(len(doc.pages)), "data": base64.b64encode(raw).decode()}
    if not imposed:
        writer = PdfWriter()
        for left, right in ((8, 1), (2, 7), (6, 3), (4, 5)):
            face = writer.add_blank_page(width * 2, height)
            for number, offset in ((left, 0), (right, width)):
                face.merge_translated_page(doc.pages[number - 1], offset, 0)
        output = io.BytesIO()
        writer.write(output)
        raw = output.getvalue()
    check(len(raw) <= 8 << 20)
    return {"kind": "preimposed" if imposed else "booklet", "data": base64.b64encode(raw).decode()}


def extract(raw, kind):
    if kind in ("print-pdf", "print-a4"):
        return print_pdf(raw, kind == "print-a4")
    src = io.BytesIO(raw)
    if kind in ("docx", "xlsx", "pptx"):
        office(raw, kind)
    if kind in ("txt", "md", "csv"):
        text = raw.decode("utf-8-sig")
        check("\0" not in text)
        if kind == "csv":
            text = table(csv.reader(io.StringIO(text)))
    elif kind == "docx":
        from docx import Document
        doc = Document(src)
        text = "\n".join(p.text for p in doc.paragraphs)
        for t in doc.tables:
            text += "\n" + table(([c.text for c in row.cells] for row in t.rows))
    elif kind == "xlsx":
        from openpyxl import load_workbook
        book = load_workbook(src, read_only=True, data_only=True, keep_links=False)
        check(len(book.worksheets) <= 20)
        text = ""
        for sheet in book.worksheets:
            check((sheet.max_column or 0) <= 100 and (sheet.max_row or 0) <= 5000)
            text += sheet.title + "\n" + table(sheet.values)
        book.close()
    elif kind == "pptx":
        from pptx import Presentation
        slides = Presentation(src).slides
        text = "\n".join(f"第 {i+1} 張\n" + "\n".join(s.text for s in slide.shapes
                            if s.has_text_frame) for i, slide in enumerate(slides))
    elif kind == "pdf":
        from pypdf import PdfReader
        check(raw.startswith(b"%PDF-"))
        doc = PdfReader(src, strict=True)
        check(not doc.is_encrypted and len(doc.pages) <= 80)
        text = "\n".join(p.extract_text() for p in doc.pages)
    elif kind in ("png", "jpg", "jpeg"):
        from PIL import Image, ImageOps
        with Image.open(src, formats=["PNG" if kind == "png" else "JPEG"]) as im:
            check(im.width * im.height <= 16000000 and not getattr(im, "is_animated", False))
            im.thumbnail((768, 768))
            out = io.BytesIO()
            # Rebuild pixels without EXIF, embedded comments or profiles.
            clean = ImageOps.exif_transpose(im).convert("RGB")
            clean.info.clear()
            clean.quantize(256).save(out, format="PNG")
            return {"image": base64.b64encode(out.getvalue()).decode()}
    else:
        raise ValueError()
    check(0 < len(text.strip()) and len(text.encode()) <= 120000)
    return {"text": text}


def render(text, kind, templates=None):
    check(0 < len(text.strip()) and len(text.encode()) <= 100000 and "\0" not in text)
    out = io.BytesIO()
    if kind == "txt":
        out.write(text.encode())
    elif kind == "docx":
        from docx import Document
        doc = templates[kind] if templates else Document()
        for line in text.splitlines():
            if line.startswith("# "):
                doc.add_heading(line[2:], level=1)
            else:
                doc.add_paragraph(line)
        doc.save(out)
    elif kind == "pptx":
        from pptx import Presentation
        deck = templates[kind] if templates else Presentation()
        pages = text.strip().split("\n---\n")
        check(len(pages) <= 32)
        for page in pages:
            title, _, body = page.strip().partition("\n")
            slide = deck.slides.add_slide(deck.slide_layouts[1])
            slide.shapes.title.text = title.lstrip("# ")
            slide.placeholders[1].text = body
        deck.save(out)
    elif kind in ("xlsx", "chart"):
        import xlsxwriter
        book = xlsxwriter.Workbook(out, {"in_memory": True, "strings_to_formulas": False,
                                         "strings_to_urls": False})
        sheet = book.add_worksheet("Data")
        rows = list(csv.reader(io.StringIO(text), strict=True))
        check(1 < len(rows) <= 5000 and 1 <= len(rows[0]) <= 100)
        for i, row in enumerate(rows):
            check(len(row) == len(rows[0]))
            for j, val in enumerate(row):
                check(len(val) < 32000)
                try:
                    num = float(val)
                    leading_zero = len(val) > 1 and val.startswith("0") and not val.startswith("0.")
                    if i == 0 or not math.isfinite(num) or leading_zero:
                        raise ValueError()
                    sheet.write_number(i, j, num)
                except ValueError:
                    check(not (kind == "chart" and j == 1 and i > 0))
                    sheet.write_string(i, j, val)
        sheet.freeze_panes(1, 0)
        if kind == "chart":
            check(len(rows[0]) >= 2)
            chart = book.add_chart({"type": "column"})
            chart.add_series({"categories": ["Data", 1, 0, len(rows)-1, 0],
                              "values": ["Data", 1, 1, len(rows)-1, 1]})
            sheet.insert_chart("E2", chart)
        book.close()
    else:
        raise ValueError()
    return {"data": base64.b64encode(out.getvalue()).decode()}


def preload():
    # Finish lazy imports and read only the bundled templates before
    # installing seccomp. No untrusted bytes are read until it is active.
    import encodings.utf_8_sig
    import encodings.cp437
    import encodings.utf_16
    import encodings.big5
    import encodings.cp950
    import encodings.gb18030
    import encodings.utf_16_be
    import encodings.utf_16_le
    import encodings.latin_1
    import encodings.cp1252
    import encodings.charmap
    import xlsxwriter
    import openpyxl
    import pypdf.filters
    from defusedxml import ElementTree
    from docx import Document
    from pptx import Presentation
    from PIL import Image, ImageOps, JpegImagePlugin, PngImagePlugin
    Image.preinit()
    return {"docx": Document(), "pptx": Presentation()}


if __name__ == "__main__":
    templates = preload()
    restrict()
    job = json.load(sys.stdin.buffer)
    answer = (extract(base64.b64decode(job["data"], validate=True), job["kind"])
              if "data" in job else render(job["text"], job["kind"], templates))
    print(json.dumps(answer, ensure_ascii=False))
