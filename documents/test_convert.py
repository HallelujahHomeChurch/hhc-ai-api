import base64
import io
import json
import subprocess
import sys
import unittest
import zipfile

from convert import extract, render, restrict


def isolated_extract(raw, kind):
    if sys.platform != "linux":
        return extract(raw, kind)
    result = subprocess.run([sys.executable, "-IB", "convert.py"], check=True,
        input=json.dumps({"kind":kind,"data":base64.b64encode(raw).decode()}).encode(), stdout=subprocess.PIPE)
    return json.loads(result.stdout)


class Documents(unittest.TestCase):
    def test_office_round_trip(self):
        for kind, text in [("docx", "# 聚會\n週報"), ("pptx", "聚會\n週報\n---\n下週\n安排"),
                           ("xlsx", "聚會,人數\n一,12\n二,8"), ("chart", "聚會,人數\n一,12\n二,8\n三,0")]:
            with self.subTest(kind=kind):
                raw = base64.b64decode(render(text, kind)["data"])
                data = isolated_extract(raw, "xlsx" if kind == "chart" else kind)["text"]
                self.assertIn("聚會", data)
                if kind == "chart":
                    self.assertIn("合計 20", data)
                    with zipfile.ZipFile(io.BytesIO(raw)) as z:
                        self.assertIn("xl/charts/chart1.xml", z.namelist())

    def test_csv(self):
        raw = "聚會,人數\n一,12\n二,0".encode("utf-8-sig")
        self.assertIn("平均 6", isolated_extract(raw, "csv")["text"])

    def test_formula_is_data(self):
        from openpyxl import load_workbook
        raw = base64.b64decode(render("A,B\n=2+2,42", "xlsx")["data"])
        cell = load_workbook(io.BytesIO(raw)).active["A2"]
        self.assertEqual(cell.data_type, "s")
        self.assertEqual(cell.value, "=2+2")

    def test_pdf(self):
        from pypdf import PdfWriter
        from pypdf.generic import NameObject, DecodedStreamObject, DictionaryObject
        doc = PdfWriter()
        page = doc.add_blank_page(200, 200)
        font = DictionaryObject({NameObject(k): NameObject(v) for k,v in
                                 [("/Type","/Font"),("/Subtype","/Type1"),("/BaseFont","/Helvetica")]})
        page[NameObject("/Resources")] = DictionaryObject({
            NameObject("/Font"): DictionaryObject({NameObject("/F1"):font})})
        stream = DecodedStreamObject()
        stream.set_data(b"BT /F1 12 Tf 10 80 Td (Hello) Tj ET")
        page[NameObject("/Contents")] = doc._add_object(stream)
        raw = io.BytesIO()
        doc.write(raw)
        self.assertIn("Hello", isolated_extract(raw.getvalue(), "pdf")["text"])

    def test_print_imposition(self):
        from pypdf import PdfReader, PdfWriter
        from pypdf.generic import NameObject, DecodedStreamObject, DictionaryObject
        doc = PdfWriter()
        descriptor = DictionaryObject()
        font = DictionaryObject({NameObject("/Type"): NameObject("/Font"),
            NameObject("/Subtype"): NameObject("/Type1"), NameObject("/BaseFont"): NameObject("/Helvetica"),
            NameObject("/FontDescriptor"): descriptor})
        for i in range(1, 9):
            page = doc.add_blank_page(210*72/25.4, 297*72/25.4)
            page[NameObject("/Resources")] = DictionaryObject({
                NameObject("/Font"): DictionaryObject({NameObject("/F1"): font})})
            stream = DecodedStreamObject()
            stream.set_data(f"BT /F1 12 Tf 10 80 Td ({i}) Tj ET".encode())
            page[NameObject("/Contents")] = doc._add_object(stream)

        def source():
            buf = io.BytesIO()
            doc.write(buf)
            return buf.getvalue()

        with self.assertRaises(ValueError):
            extract(source(), "print-pdf")
        # Synthetic stream exercises the embedding check, not glyph rendering.
        program = DecodedStreamObject()
        program.set_data(b"test")
        descriptor[NameObject("/FontFile")] = doc._add_object(program)
        raw = source()
        plain = isolated_extract(raw, "print-a4")
        self.assertEqual((plain["kind"], plain["text"], base64.b64decode(plain["data"])), ("a4", "8", raw))
        result = isolated_extract(raw, "print-pdf")
        self.assertEqual(result["kind"], "booklet")
        self.assertEqual(result, isolated_extract(raw, "print-pdf"))
        proof = base64.b64decode(result["data"])
        pages = PdfReader(io.BytesIO(proof)).pages
        self.assertEqual(["".join(p.extract_text().split()) for p in pages], ["81", "27", "63", "45"])
        self.assertEqual(isolated_extract(proof, "print-pdf"), dict(result, kind="preimposed"))
        with self.assertRaises(ValueError):
            extract(raw, "print-a3")
        plain_a3 = isolated_extract(proof, "print-a3")
        self.assertEqual((plain_a3["kind"], plain_a3["text"], base64.b64decode(plain_a3["data"])),
                         ("a3", "4", proof))
        page.rotate(90)
        with self.assertRaises(ValueError):
            extract(source(), "print-pdf")

    def test_images(self):
        from PIL import Image
        for kind in ("png", "jpeg"):
            raw = io.BytesIO()
            Image.new("RGB", (1300, 600)).save(raw, kind)
            img = isolated_extract(raw.getvalue(), kind)
            self.assertTrue(base64.b64decode(img["image"]).startswith(b"\x89PNG"))

    def test_rejected(self):
        for raw, kind in [(b"\0", "txt"), (b"x"*120001, "txt"), (b"no", "pdf"), (b"raw", "exe")]:
            with self.assertRaises(ValueError):
                extract(raw, kind)
        for name in ("word/vbaProject.bin", "../escape", "word/activeX/file", "word/_rels/a.rels"):
            raw = io.BytesIO()
            with zipfile.ZipFile(raw, "w") as z:
                z.writestr("word/document.xml", "<doc/>")
                z.writestr(name, '<R><rel TargetMode="External"/></R>')
            with self.assertRaises(ValueError):
                extract(raw.getvalue(), "docx")

    @unittest.skipUnless(sys.platform == "linux", "Linux worker")
    def test_sandbox(self):
        subprocess.run([sys.executable, "-B", "-c", """
from convert import restrict
import os, socket
restrict()
for op in (socket.socket, socket.socketpair, lambda: open('/proc/1/environ'),
           lambda: open('/etc/passwd'), lambda: os.open('/tmp/isolated', os.O_CREAT | os.O_WRONLY)):
    try: op()
    except PermissionError: pass
    else: raise AssertionError()
"""], check=True)
        result = subprocess.run([sys.executable, "-IB", "convert.py"], check=True,
            input=json.dumps({"kind":"docx","text":"test"}).encode(), stdout=subprocess.PIPE)
        self.assertTrue(json.loads(result.stdout)["data"])


if __name__ == "__main__":
    unittest.main()
