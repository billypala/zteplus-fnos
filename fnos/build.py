#!/usr/bin/env python3
"""Build the fnOS .fpk package for ZTEPlus.

Usage (from anywhere):
    python3 fnos/build.py
    python3 fnos/build.py --version 2.4.3 --upstream-sha 2256cb3 --out-dir dist

Environment variables:
    FNPACK_BIN   fnpack executable (default: `fnpack` on PATH)
    FNPACK_KEY   developer private key file  (optional; defaults to imported cert)
    FNPACK_CERT  developer certificate file  (optional; defaults to imported cert)
    GO_BIN       go executable (default: `go`)
    FNOS_SKIP_GO=1  reuse app/bin/zteplus if already present in the template (local tests)

The script never mutates tracked files: it stages everything under a temporary
directory, compiles src/zteplus for linux/amd64, renders fnos/template, runs
`fnpack build`, and writes dist/zteplus.fpk + dist/SHA256SUMS.txt.
"""
from __future__ import annotations

import argparse
import hashlib
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
TEMPLATE = ROOT / "fnos" / "template"
APPNAME = "zteplus"

DESC = (
    "ZTEPlus 控制台的飞牛 fnOS 打包版（非官方）：将上游 Go 零依赖 Web 面板运行在 fnOS 上，"
    "默认监听 9099 端口，可从桌面图标用浏览器打开。"
    "路由器端插件、硬件调优与 DNS 接管等功能需在受支持的中兴路由器上运行原版。"
)


def log(msg: str) -> None:
    print(f"[fnos-build] {msg}", flush=True)


def run(cmd: list[str], cwd: Path | None = None, env: dict | None = None) -> None:
    log("run: " + " ".join(str(c) for c in cmd))
    subprocess.run(cmd, cwd=str(cwd) if cwd else None, env=env, check=True)


def detect_version() -> str:
    """Detect upstream version from docs/versions/vX.Y.Z.md (highest semver)."""
    versions: list[tuple[int, ...]] = []
    vdir = ROOT / "docs" / "versions"
    if vdir.is_dir():
        for p in vdir.iterdir():
            m = re.fullmatch(r"v(\d+(?:\.\d+){1,3})\.md", p.name)
            if m:
                versions.append(tuple(int(x) for x in m.group(1).split(".")))
    if not versions:
        raise SystemExit("cannot detect upstream version: docs/versions/v*.md not found")
    return ".".join(str(x) for x in max(versions))


def detect_sha() -> str:
    try:
        out = subprocess.check_output(
            ["git", "rev-parse", "HEAD"], cwd=str(ROOT), stderr=subprocess.DEVNULL, text=True
        ).strip()
        if out:
            return out
    except Exception:
        pass
    return "local"


def copy_template(dst: Path) -> None:
    if not TEMPLATE.is_dir():
        raise SystemExit(f"template missing: {TEMPLATE}")
    shutil.copytree(TEMPLATE, dst, dirs_exist_ok=True)


def render_manifest(stage: Path, version: str, changelog: str) -> None:
    p = stage / "manifest"
    text = p.read_text(encoding="utf-8")
    text = text.replace("{{VERSION}}", version).replace("{{DESC}}", DESC).replace("{{CHANGELOG}}", changelog)
    if "{{" in text:
        raise SystemExit("unresolved placeholder in manifest")
    p.write_text(text, encoding="utf-8", newline="\n")


def compile_go(stage: Path, version: str, sha: str) -> None:
    go_bin = os.environ.get("GO_BIN") or "go"
    out_bin = stage / "app" / "bin" / "zteplus"
    out_bin.parent.mkdir(parents=True, exist_ok=True)
    short_sha = sha[:7] if sha else "local"
    ldflags = (
        f"-s -w -X main.buildVersion=v{version}-fnos -X zteplus/internal/model.Version=v{version} "
        f"-X main.buildCommit={short_sha}"
    )
    env = dict(os.environ)
    env.update({"CGO_ENABLED": "0", "GOOS": "linux", "GOARCH": "amd64"})
    run(
        [
            go_bin, "build", "-trimpath", "-buildvcs=false",
            "-ldflags", ldflags,
            "-o", str(out_bin), ".",
        ],
        cwd=ROOT / "src" / "zteplus",
        env=env,
    )
    if not out_bin.is_file() or out_bin.stat().st_size < 1_000_000:
        raise SystemExit("go build produced no usable linux binary")
    log(f"compiled {out_bin.name}: {out_bin.stat().st_size} bytes")


def ensure_executable_bits(stage: Path) -> None:
    for rel in ("cmd/main", "cmd/install_init", "cmd/install_callback", "cmd/config_init",
                "cmd/config_callback", "cmd/uninstall_init", "cmd/uninstall_callback",
                "cmd/upgrade_init", "cmd/upgrade_callback", "wizard/install"):
        p = stage / rel
        if p.exists():
            try:
                p.chmod(0o755)
            except OSError:
                pass


def find_fpk(out_dir: Path, stage: Path) -> Path:
    candidates = [out_dir / f"{APPNAME}.fpk"]
    candidates += list(out_dir.glob("*.fpk"))
    candidates += list(stage.glob("*.fpk"))
    candidates += list(stage.parent.glob("*.fpk"))
    for c in candidates:
        if c.is_file():
            return c
    raise SystemExit("fnpack build finished but no .fpk file was found")


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--version", default="", help="upstream version, e.g. 2.4.3 (auto-detected when empty)")
    ap.add_argument("--upstream-sha", default="", help="upstream commit sha recorded into build metadata")
    ap.add_argument("--out-dir", default=str(ROOT / "dist"))
    ap.add_argument("--skip-go", action="store_true", help="reuse an existing template binary (debug only)")
    args = ap.parse_args()

    version = args.version.strip().lstrip("v") or detect_version()
    sha = args.upstream_sha.strip() or detect_sha()
    out_dir = Path(args.out_dir).resolve()
    out_dir.mkdir(parents=True, exist_ok=True)
    changelog = (
        f"基于上游 v{version} 自动打包的 ZTEPlus fnOS 面板包（x86_64）。"
        "桌面图标打开 http://<NAS>:9099，首次访问请先设置面板管理员密码。"
    )

    stage = Path(tempfile.mkdtemp(prefix="zteplus-fnos-stage-"))
    try:
        copy_template(stage)
        render_manifest(stage, version, changelog)

        if args.skip_go:
            prebuilt = stage / "app" / "bin" / "zteplus"
            if not prebuilt.is_file():
                raise SystemExit("--skip-go requested but template has no app/bin/zteplus")
        else:
            compile_go(stage, version, sha)

        ensure_executable_bits(stage)

        fnpack = os.environ.get("FNPACK_BIN") or "fnpack"
        cmd = [fnpack, "build", "--directory", str(stage)]
        key = os.environ.get("FNPACK_KEY", "").strip()
        cert = os.environ.get("FNPACK_CERT", "").strip()
        if key and cert:
            cmd += ["--key", key, "--cert", cert]
            log("signing with explicit developer certificate from env")
        run(cmd, cwd=out_dir)

        built = find_fpk(out_dir, stage)
        final = out_dir / f"{APPNAME}.fpk"
        if built.resolve() != final.resolve():
            shutil.copy2(built, final)
            if built.resolve().parent != out_dir.resolve() or built.name != final.name:
                try:
                    built.unlink()
                except OSError:
                    pass
        elif built.name != final.name:
            built.rename(final)

        digest = hashlib.sha256(final.read_bytes()).hexdigest()
        (out_dir / "SHA256SUMS.txt").write_text(f"{digest}  {final.name}\n", encoding="utf-8", newline="\n")
        meta = {
            "appname": APPNAME, "version": version, "upstream_sha": sha,
            "file": final.name, "size": final.stat().st_size, "sha256": digest,
        }
        (out_dir / "build-meta.json").write_text(json.dumps(meta, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
        log(f"OK -> {final} ({final.stat().st_size} bytes) sha256={digest}")
        log(f"META version={version} upstream_sha={sha}")
        return 0
    finally:
        shutil.rmtree(stage, ignore_errors=True)


if __name__ == "__main__":
    sys.exit(main())
