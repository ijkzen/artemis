#!/usr/bin/env python3
"""Merge the local relay server enrollment with existing remote static ones.

Reads the locally rendered server list (the current server identity) and the
previously deployed remote artemis-relay.jsonc (JSONC comments and trailing
commas tolerated), merges their `servers` arrays by relay_id with the local
entry winning on conflicts, deduplicates, and writes the merged list to --out.
Only counts are printed; no token hashes or names leave this script.
"""

import argparse
import json
import os
import sys


def parse_jsonc(raw, label):
	"""Strip JSONC comments and trailing commas outside strings, then parse."""
	out = []
	i = 0
	n = len(raw)
	in_string = False
	escape = False
	while i < n:
		ch = raw[i]
		if in_string:
			out.append(ch)
			if escape:
				escape = False
			elif ch == "\\":
				escape = True
			elif ch == '"':
				in_string = False
			i += 1
			continue
		if ch == '"':
			in_string = True
			out.append(ch)
			i += 1
			continue
		if ch == "/" and i + 1 < n and raw[i + 1] == "/":
			i += 2
			while i < n and raw[i] != "\n":
				i += 1
			continue
		if ch == "/" and i + 1 < n and raw[i + 1] == "*":
			end = raw.find("*/", i + 2)
			i = n if end < 0 else end + 2
			continue
		out.append(ch)
		i += 1

	text = "".join(out)
	cleaned = []
	in_string = False
	escape = False
	i = 0
	while i < len(text):
		ch = text[i]
		if in_string:
			cleaned.append(ch)
			if escape:
				escape = False
			elif ch == "\\":
				escape = True
			elif ch == '"':
				in_string = False
			i += 1
			continue
		if ch == '"':
			in_string = True
			cleaned.append(ch)
			i += 1
			continue
		if ch == ",":
			j = i + 1
			while j < len(text) and text[j] in " \t\r\n":
				j += 1
			if j < len(text) and text[j] in "]}":
				i += 1
				continue
		cleaned.append(ch)
		i += 1

	document = "".join(cleaned).strip()
	if not document:
		return None
	try:
		return json.loads(document)
	except json.JSONDecodeError as exc:
		raise SystemExit(f"merge_servers: {label} is not valid JSONC: {exc}") from None


def validate_entries(entries, label):
	if not isinstance(entries, list):
		raise SystemExit(f"merge_servers: {label} must be a JSON array")
	out = []
	for idx, entry in enumerate(entries):
		if not isinstance(entry, dict) or not isinstance(entry.get("relay_id"), str) or not entry["relay_id"]:
			raise SystemExit(f"merge_servers: {label}[{idx}] is missing a valid relay_id")
		out.append(entry)
	return out


def load_local(path):
	try:
		with open(path, encoding="utf-8") as fh:
			doc = json.load(fh)
	except (OSError, json.JSONDecodeError) as exc:
		raise SystemExit(f"merge_servers: local server list {path}: {exc}") from None
	return validate_entries(doc, "local server list")


def load_remote(path):
	if not path or not os.path.exists(path):
		return []
	try:
		with open(path, encoding="utf-8") as fh:
			raw = fh.read()
	except OSError as exc:
		raise SystemExit(f"merge_servers: existing remote config: {exc}") from None
	if not raw.strip():
		return []
	doc = parse_jsonc(raw, "existing remote config")
	if doc is None:
		return []
	if not isinstance(doc, dict):
		raise SystemExit("merge_servers: existing remote config must be a JSON object")
	servers = doc.get("servers")
	if servers is None:
		return []
	return validate_entries(servers, "existing remote config servers")


def merge(remote_entries, local_entries):
	merged = []
	positions = {}
	for entry in remote_entries:
		relay_id = entry["relay_id"]
		if relay_id in positions:
			continue
		positions[relay_id] = len(merged)
		merged.append(entry)
	for entry in local_entries:
		relay_id = entry["relay_id"]
		if relay_id in positions:
			merged[positions[relay_id]] = entry
		else:
			positions[relay_id] = len(merged)
			merged.append(entry)
	return merged


def write_private_json(path, value):
	out_dir = os.path.dirname(os.path.abspath(path))
	os.makedirs(out_dir, exist_ok=True)
	tmp = f"{path}.tmp.{os.getpid()}"
	fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
	try:
		with os.fdopen(fd, "w", encoding="utf-8") as fh:
			json.dump(value, fh, indent=2)
			fh.write("\n")
			fh.flush()
			os.fsync(fh.fileno())
		os.chmod(tmp, 0o600)
		os.replace(tmp, path)
	except BaseException:
		try:
			os.unlink(tmp)
		except OSError:
			pass
		raise


def main():
	parser = argparse.ArgumentParser(description=__doc__)
	parser.add_argument("--local", required=True, help="local server list JSON array")
	parser.add_argument("--remote", dest="remote_path", default="", help="existing remote artemis-relay.jsonc (optional)")
	parser.add_argument("--out", required=True, help="merged server list output path")
	args = parser.parse_args()

	local_entries = load_local(args.local)
	remote_entries = load_remote(args.remote_path)
	merged = merge(remote_entries, local_entries)
	write_private_json(args.out, merged)
	print(f"merge_servers: {len(merged)} server entries ({len(local_entries)} local, {len(remote_entries)} existing remote)")


if __name__ == "__main__":
	main()
