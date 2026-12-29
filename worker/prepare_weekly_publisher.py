"""Create and review a candidate patch for the original Gateway publisher.

This utility never modifies the input publisher or installs anything. The
operator can compare the staged candidate and exact hashes before deployment.
"""

import argparse
import hashlib
from pathlib import Path


PUBLISHER_SHA256 = "f9d24aef68a7a21d871b3f57004c8b95888110589d58f9449fe82b98291d9bbb"
FRAGMENT_SHA256 = "9f449d61b5ab80658d23d7896aa182535c0991a97fd95f30fce78f6c8910e17c"
FRAGMENT_START = b"        encoded=json.dumps(payload,sort_keys=True,ensure_ascii=False)\r\n"
FRAGMENT_END = b"        return self.query(actor,draft['issue'])[0]\r\n"


def reviewed_replace(raw, old, new):
    if raw.count(old) != 1:
        raise ValueError("publisher commit boundary did not match")
    return raw.replace(old, new)


def patch_fragment(fragment):
    # The actual Windows source fragment (lines 139–166) is exactly 2,405
    # CRLF bytes. Reject line-ending or code drift before adding the hook.
    if len(fragment) != 2405 or hashlib.sha256(fragment).hexdigest() != FRAGMENT_SHA256:
        raise ValueError("publisher commit fragment digest mismatch")
    patched = reviewed_replace(fragment, FRAGMENT_START, (
        b"        def sync_published_snapshot():\r\n"
        b"            try:\r\n"
        b"                from .weekly_snapshot import after_publish_commit\r\n"
        b"                after_publish_commit(self.db)\r\n"
        b"            except Exception:\r\n"
        b"                import logging\r\n"
        b"                logging.getLogger(__name__).warning('Published weekly snapshot exporter unavailable')\r\n"
        + FRAGMENT_START
    ))
    patched = reviewed_replace(patched,
        b"                    self.db.commit();return json.loads(prior['result'])\r\n",
        b"                    self.db.commit()\r\n"
        b"                    try:\r\n"
        b"                        return json.loads(prior['result'])\r\n"
        b"                    finally:\r\n"
        b"                        sync_published_snapshot()\r\n")
    patched = reviewed_replace(patched,
        b"                if old['payload']==encoded:self.db.commit();return self._decode(old)\r\n",
        b"                if old['payload']==encoded:\r\n"
        b"                    self.db.commit()\r\n"
        b"                    try:\r\n"
        b"                        return self._decode(old)\r\n"
        b"                    finally:\r\n"
        b"                        sync_published_snapshot()\r\n")
    patched = reviewed_replace(patched,
        b"        except BaseException:self.db.rollback();raise\r\n" + FRAGMENT_END,
        b"        except BaseException:self.db.rollback();raise\r\n"
        b"        try:\r\n"
        b"            return self.query(actor,draft['issue'])[0]\r\n"
        b"        finally:\r\n"
        b"            sync_published_snapshot()\r\n")
    return patched


def patch_publisher(raw):
    # Pin the complete original file, not just a function name or broad text
    # replacement. Any other source version needs another readonly review.
    if hashlib.sha256(raw).hexdigest() != PUBLISHER_SHA256:
        raise ValueError("original publisher source digest mismatch")
    if raw.count(FRAGMENT_START) != 1 or raw.count(FRAGMENT_END) != 1:
        raise ValueError("publisher commit boundaries are not unique")
    start = raw.index(FRAGMENT_START)
    end = raw.index(FRAGMENT_END) + len(FRAGMENT_END)
    if end <= start:
        raise ValueError("publisher commit boundaries reversed")
    result = raw[:start] + patch_fragment(raw[start:end]) + raw[end:]
    compile(result, "church_weekly.py", "exec")
    return result


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--source", type=Path, required=True)
    parser.add_argument("--output", type=Path, help="optional new staging file; never overwrites an existing file")
    args = parser.parse_args()
    original = args.source.read_bytes()
    candidate = patch_publisher(original)
    print("Original SHA256", hashlib.sha256(original).hexdigest())
    print("Candidate SHA256", hashlib.sha256(candidate).hexdigest())
    if args.output is not None:
        with args.output.open("xb") as target:
            target.write(candidate)
        print("Candidate staged")
    else:
        print("Preview only; source unchanged")


if __name__ == "__main__":
    main()
