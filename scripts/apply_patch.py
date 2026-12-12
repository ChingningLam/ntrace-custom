#!/usr/bin/env python3
"""Apply the custom GeoIP overlay onto a clean checkout of nxtrace/NTrace-core."""

from __future__ import annotations

import pathlib
import re
import shutil
import sys


def patch_ipgeo_go(upstream: pathlib.Path) -> None:
    target = upstream / "ipgeo" / "ipgeo.go"
    content = target.read_text(encoding="utf-8")

    if "SourceNamespaceCustomAPI" in content:
        print("ipgeo/ipgeo.go already patched, skipping.")
        return

    anchor = 'case "IPDB.ONE":\n\t\treturn staticSourceDescriptor(IPDBOne, SourceNamespaceIPDBOne)'
    injection = (
        anchor
        + '\n\tcase "CUSTOM", "CUSTOM-API":\n'
        + "\t\treturn staticSourceDescriptor(CustomAPI, SourceNamespaceCustomAPI)"
    )

    if anchor not in content:
        raise RuntimeError(
            "Could not find expected IPDB.ONE case anchor in ipgeo/ipgeo.go; "
            "upstream may have refactored sourceDescriptor()."
        )

    target.write_text(content.replace(anchor, injection, 1), encoding="utf-8")
    print("Patched ipgeo/ipgeo.go")


def patch_cmd_go(upstream: pathlib.Path) -> None:
    target = upstream / "cmd" / "cmd.go"
    content = target.read_text(encoding="utf-8")

    if "ipgeo.CustomAPIProvider" in content:
        print("cmd/cmd.go already patched, skipping.")
        return

    func_pattern = re.compile(
        r"(func registerDataProviderFlag\(parser \*argparse\.Parser\) \*string \{)(.*?)(\n\})",
        re.DOTALL,
    )
    match = func_pattern.search(content)
    if not match:
        raise RuntimeError(
            "Could not locate registerDataProviderFlag() in cmd/cmd.go; "
            "upstream CLI flag registration may have changed."
        )

    body = match.group(2)

    # 1. Add CustomAPIProvider aliases to the Selector choices slice.
    slice_marker = "ipgeo.NextTraceAPIProvider,"
    if slice_marker not in body:
        raise RuntimeError("Could not find ipgeo.NextTraceAPIProvider in selector list.")
    body = body.replace(
        slice_marker,
        'ipgeo.CustomAPIProvider, "Custom", ' + slice_marker,
        1,
    )

    # 2. Switch default data provider to CustomAPIProvider.
    default_marker = "Default: ipgeo.NextTraceAPIProvider,"
    if default_marker not in body:
        raise RuntimeError("Could not find Default: ipgeo.NextTraceAPIProvider in registerDataProviderFlag().")
    body = body.replace(default_marker, "Default: ipgeo.CustomAPIProvider,", 1)

    # 3. Advertise custom provider in help text.
    body = body.replace("[NextTrace-API,", "[custom, NextTrace-API,", 1)

    new_content = content[: match.start(2)] + body + content[match.end(2) :]

    # 4. Allow hybrid custom mode to prepare NextTrace official WebSocket asynchronously.
    init_pattern = re.compile(
        r"(func initNextTraceAPIRuntime\(ctx context\.Context, dataOrigin, powProvider \*string, async bool\) \(\*wshandle\.WsConn, bool\) \{)(.*?)(\n\})",
        re.DOTALL,
    )
    init_match = init_pattern.search(new_content)
    if not init_match:
        raise RuntimeError(
            "Could not locate initNextTraceAPIRuntime() in cmd/cmd.go; "
            "upstream runtime initialization may have changed."
        )
    init_body = init_match.group(2)
    if "NeedsNextTraceAPIRuntime" not in init_body:
        init_body = init_body.replace(
            "if !ipgeo.IsNextTraceAPIProvider(*dataOrigin)",
            "if !ipgeo.NeedsNextTraceAPIRuntime(*dataOrigin)",
        )
        ws_anchor = "\tvar nextTraceAPIV3WS *wshandle.WsConn"
        if ws_anchor not in init_body:
            raise RuntimeError("Could not find nextTraceAPIV3WS anchor in initNextTraceAPIRuntime().")
        init_body = init_body.replace(
            ws_anchor,
            "\tif ipgeo.IsCustomAPIProvider(*dataOrigin) {\n\t\tasync = true\n\t}\n" + ws_anchor,
            1,
        )
        new_content = new_content[: init_match.start(2)] + init_body + new_content[init_match.end(2) :]

    target.write_text(new_content, encoding="utf-8")
    print("Patched cmd/cmd.go")


def patch_printer_realtime_common(upstream: pathlib.Path) -> None:
    target = upstream / "printer" / "realtime_common.go"
    content = target.read_text(encoding="utf-8")

    if "renderAdaptiveRealtimeHopLine(" in content:
        print("printer/realtime_common.go already patched, skipping.")
        return

    anchor = "func renderRealtimeHopLine(res *trace.Result, ttl int, group hoprender.Group, blockDisplay bool) {\n"
    injection = (
        anchor
        + "\trenderAdaptiveRealtimeHopLine(res, ttl, group, blockDisplay)\n"
        + "\treturn\n"
    )
    if anchor not in content:
        raise RuntimeError(
            "Could not find renderRealtimeHopLine() anchor in printer/realtime_common.go; "
            "upstream printer implementation may have changed."
        )

    target.write_text(content.replace(anchor, injection, 1), encoding="utf-8")
    print("Patched printer/realtime_common.go")


def copy_overlay_files(repo_root: pathlib.Path, upstream: pathlib.Path) -> None:
    overlay_dir = repo_root / "overlay"
    if not overlay_dir.is_dir():
        raise RuntimeError(f"Overlay directory not found: {overlay_dir}")

    for src in overlay_dir.rglob("*"):
        if src.is_dir():
            continue
        rel = src.relative_to(overlay_dir)
        dst = upstream / rel
        dst.parent.mkdir(parents=True, exist_ok=True)
        shutil.copy2(src, dst)
        print(f"Copied overlay/{rel}")


def main() -> int:
    if len(sys.argv) != 2:
        print(f"Usage: {sys.argv[0]} <path-to-upstream-NTrace-core>", file=sys.stderr)
        return 2

    repo_root = pathlib.Path(__file__).resolve().parent.parent
    upstream = pathlib.Path(sys.argv[1]).resolve()
    if not (upstream / "go.mod").is_file():
        print(f"Error: {upstream} does not look like NTrace-core (go.mod missing)", file=sys.stderr)
        return 1

    copy_overlay_files(repo_root, upstream)
    patch_ipgeo_go(upstream)
    patch_cmd_go(upstream)
    patch_printer_realtime_common(upstream)
    print("Overlay applied successfully.")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
