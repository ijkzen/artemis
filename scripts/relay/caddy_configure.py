#!/usr/bin/env python3
"""Idempotently route one hostname to the local artemis-relay upstream in Caddyfile.

Also removes legacy matcher/handle pairs (such as the retired artemis-hub entry)
named with --remove-matcher. Brace counting ignores quoted strings and comments.
"""

import argparse
import os
import re
import sys


def code_part(line: str) -> str:
    out = []
    in_quote = False
    escaped = False
    for ch in line:
        if escaped:
            escaped = False
            continue
        if in_quote and ch == "\\":
            escaped = True
            continue
        if ch == '"':
            in_quote = not in_quote
            continue
        if ch == "#" and not in_quote:
            break
        if not in_quote:
            out.append(ch)
    return "".join(out)


def open_top_level_blocks(lines):
    """Yield (start_index, end_index_exclusive, first_code) for brace blocks."""
    blocks = []
    depth = 0
    start = None
    for i, line in enumerate(lines):
        code = code_part(line)
        if depth == 0 and "{" in code:
            start = i
        depth += code.count("{") - code.count("}")
        if start is not None and depth == 0:
            blocks.append((start, i + 1, code_part(lines[start]).strip()))
            start = None
        if depth < 0:
            raise ValueError(f"unbalanced braces at line {i + 1}")
    if depth != 0:
        raise ValueError("unbalanced braces at end of file")
    return blocks


def site_host(first_code: str) -> str:
    head = first_code.split("{", 1)[0].strip()
    # A site block header like `*.example.com {` or `example.com:443 {`.
    return head.split()[0] if head else ""


def matches_domain(site: str, domain: str) -> bool:
    host = site.split(":", 1)[0].rstrip(".")
    if host == domain:
        return True
    if host.startswith("*.") and domain.endswith(host[1:]):
        rest = domain[: -len(host[1:])]
        # A wildcard label covers exactly one label (relay.ijkzen.cn, not a.b.ijkzen.cn).
        return rest != "" and "." not in rest
    return False


def find_handle_block(lines, matcher_name: str):
    """Return (start, end) removing optional @matcher line plus handle block."""
    for i, line in enumerate(lines):
        stripped = code_part(line).strip()
        if stripped == f"handle {matcher_name}" or stripped.startswith(f"handle {matcher_name} ") or stripped.startswith(f"handle {matcher_name} {{"):
            if "{" not in stripped:
                # Opening brace on the next line.
                if i + 1 >= len(lines) or "{" not in code_part(lines[i + 1]):
                    raise ValueError(f"handle {matcher_name} has no opening brace")
                end = find_closing(lines, i + 1)
                start = i
            else:
                end = find_closing(lines, i)
                start = i
            # Include the matcher definition line directly above (or separated by blanks).
            j = start - 1
            while j >= 0 and lines[j].strip() == "":
                j -= 1
            if j >= 0 and code_part(lines[j]).strip().startswith(matcher_name + " ") or (
                j >= 0 and code_part(lines[j]).strip() == matcher_name
            ):
                # Only swallow it when it declares this matcher (`@name host ...`).
                decl = code_part(lines[j]).strip()
                if decl.split()[0] == matcher_name and len(decl.split()) >= 2:
                    start = j
            return start, end
    return None


def find_closing(lines, open_idx: int) -> int:
    depth = 0
    for k in range(open_idx, len(lines)):
        code = code_part(lines[k])
        depth += code.count("{") - code.count("}")
        if depth == 0:
            return k + 1
    raise ValueError(f"unclosed block at line {open_idx + 1}")


def remove_top_level_site(lines, domain: str):
    blocks = open_top_level_blocks(lines)
    for start, end, first in reversed(blocks):
        host = site_host(first).split(":", 1)[0]
        if host == domain and not host.startswith("*"):
            # Remove trailing blank lines left by the removed block (keep one separator).
            del lines[start:end]
            while start < len(lines) and lines[start].strip() == "" and (
                start == 0 or lines[start - 1].strip() == ""
            ):
                del lines[start]


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--path", required=True)
    parser.add_argument("--domain", required=True)
    parser.add_argument("--upstream", required=True)
    parser.add_argument("--remove-matcher", action="append", default=[])
    parser.add_argument("--remove-domain", action="append", default=[])
    args = parser.parse_args()

    with open(args.path, "r", encoding="utf-8") as fh:
        lines = fh.read().splitlines()

    # Drop legacy top-level sites for explicitly retired domains (e.g. hub.ijkzen.cn).
    for dom in args.remove_domain:
        remove_top_level_site(lines, dom)

    # Drop managed matchers anywhere in the file (wildcard subroute handles).
    relay_insert_at = None
    for matcher in ["@artemis_relay"] + list(args.remove_matcher):
        while True:
            found = find_handle_block(lines, matcher)
            if not found:
                break
            start, end = found
            del lines[start:end]
            # Swallow one adjacent blank line so neighbouring comments stay
            # attached to their own rules.
            if start < len(lines) and lines[start].strip() == "" and (
                start > 0 and lines[start - 1].strip() != ""
            ):
                del lines[start]
            elif start > 0 and lines[start - 1].strip() == "" and (
                start < len(lines) and lines[start].strip() != ""
            ):
                del lines[start - 1]
                start -= 1
            if matcher == "@artemis_relay" and relay_insert_at is None:
                relay_insert_at = start

    blocks = open_top_level_blocks(lines)
    wildcard_block = None
    exact_block = None
    for start, end, first in blocks:
        head_hosts = [h for h in re.split(r"[,\s]+", first.split("{", 1)[0].strip()) if h]
        for h in head_hosts:
            host = h.split(":", 1)[0]
            if host == args.domain and not host.startswith("*"):
                exact_block = (start, end)
            elif matches_domain(h, args.domain) and host.startswith("*") and wildcard_block is None:
                wildcard_block = (start, end)

    if exact_block is not None:
        start, end = exact_block
        replaced = False
        for k in range(start + 1, end - 1):
            if code_part(lines[k]).strip().startswith("reverse_proxy "):
                lines[k] = f"\treverse_proxy {args.upstream}"
                replaced = True
                break
        if not replaced:
            lines[start + 1 : start + 1] = [f"\treverse_proxy {args.upstream}"]
    elif wildcard_block is not None:
        start, end = wildcard_block
        insert_at = start + 1
        if relay_insert_at is not None and start < relay_insert_at < end:
            insert_at = relay_insert_at
        block_lines = [
            f"\t@artemis_relay host {args.domain}",
            "\thandle @artemis_relay {",
            f"\t\treverse_proxy {args.upstream}",
            "\t}",
            "",
        ]
        lines[insert_at:insert_at] = block_lines
    else:
        if lines and lines[-1].strip() != "":
            lines.append("")
        lines.extend(
            [
                f"{args.domain} {{",
                f"\treverse_proxy {args.upstream}",
                "}",
            ]
        )

    # Tidy leading blank lines inside blocks created by removal.
    text = "\n".join(lines) + "\n"
    text = re.sub(r"\n{3,}", "\n\n", text)

    directory = os.path.dirname(os.path.abspath(args.path))
    st = os.stat(args.path)
    tmp = os.path.join(directory, f".Caddyfile.tmp.{os.getpid()}")
    with open(tmp, "w", encoding="utf-8") as fh:
        fh.write(text)
    os.chmod(tmp, st.st_mode & 0o777)
    try:
        os.chown(tmp, st.st_uid, st.st_gid)
    except PermissionError:
        pass
    os.replace(tmp, args.path)
    return 0


if __name__ == "__main__":
    sys.exit(main())
