#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""AIM 官方表情包批量入库（系列 -> 对象存储 + DB + manifest）。

适用场景
--------
从开放平台下载的表情包，已经按「系列」分好目录，每张表情有主图（动图 GIF/WebP 也算）
和对应缩略图。本脚本一次性完成：

  1. 扫描目录，识别「主图 + 缩略图」配对，读真实图片元数据（尺寸/帧数/时长/sha256）
  2. 按服务端限制校验（2MiB / 1024px / 1MP / 300 帧 / 20s），不合规直接跳过并报错
  3. 上传主图与缩略图到对象存储（S3/RustFS）：
       主图   sticker/official/<pack_id>/<asset_id>.<png|jpg|gif|webp>
       缩略图 sticker/official/<pack_id>/<asset_id>.thumb.png   （统一转 PNG）
  4. 写库 im_sticker_pack / im_sticker_sticker（含 object_key / thumbnail_object_key / object_verified_at）
  5. 合并 pkg/stickerlibrary/assets/manifest.json（客户端面板的目录来源，必须写，否则 App 看不到）
  6. 默认把素材复制进 tools/sticker-ops/assets/<pack_id>/（Go 运维工具与仓库约定的源头目录）

用法
----
  # 只看会导入什么，不写任何东西
  python tools/sticker-ops/sticker_import.py import --src D:/stickers/下载目录 --dry-run

  # 真正导入（上传对象 + 写库 + 改 manifest + 复制素材）
  python tools/sticker-ops/sticker_import.py import --src D:/stickers/下载目录

  # 只导入某一个系列，自定义分类与作者
  python tools/sticker-ops/sticker_import.py import --src D:/stickers/下载目录/小团子 \
      --pack-id aim_daily_02 --name "小团子·日常2" --category daily --author "AIM Sticker Studio"

  # 扫描报告（不连库、不传文件）
  python tools/sticker-ops/sticker_import.py scan --src D:/stickers/下载目录

  # 校验已入库的系列：对象是否存在、sha256 是否一致
  python tools/sticker-ops/sticker_import.py verify --pack-id aim_daily_01

目录约定
--------
  <src>/
    系列A/                    <- 一个子目录 = 一个表情包（pack）
      hello.png               <- 主图
      hello_thumb.png         <- 缩略图（后缀 _thumb / .thumb / -thumb / _small / @2x 均可）
      dance.gif               <- 动图，主图就是 GIF/WebP
      dance_thumb.png
    系列B/
      thumbs/cover.png        <- 也支持把缩略图集中放 thumb/ thumbs/ 子目录
      cover.png

缩略图识别顺序：同目录同名后缀 -> thumbs/ 子目录同名 -> 主图本身（静态图可省略缩略图）。

依赖
----
  python -m pip install pillow boto3 psycopg2-binary

配置（默认值可用环境变量或命令行覆盖）
------------------------------------
  S3:   S3_ENDPOINT=http://127.0.0.1:10005  S3_BUCKET=aim
        S3_ACCESS_KEY=root                  S3_SECRET_KEY=...
  PG:   AIM_PG_DSN=postgresql://aim:***@8.134.58.183:6432/aim
"""

from __future__ import annotations

import argparse
import hashlib
import json
import mimetypes
import os
import re
import shutil
import sys
import unicodedata
from dataclasses import dataclass, field
from datetime import datetime, timezone
from io import BytesIO
from pathlib import Path

try:
    from PIL import Image
except ImportError:  # pragma: no cover
    sys.exit("缺少 Pillow，请先执行：python -m pip install pillow")

# --------------------------------------------------------------------------- 常量

IMG_EXTS = {".png", ".jpg", ".jpeg", ".gif", ".webp"}
THUMB_SUFFIXES = ("_thumb", ".thumb", "-thumb", "_thumbnail", "_small", "_preview", "@2x", "_t")
THUMB_DIRS = ("thumb", "thumbs", "thumbnail", "thumbnails", "_thumb")

# 与服务端 pkg/stickerstore/validate.go 保持一致
MAX_FILE_BYTES = 2 << 20      # 2 MiB
MAX_DIMENSION = 1024          # 单边像素
MAX_PIXELS = 1024 * 1024      # 总像素
MAX_GIF_FRAMES = 300
MAX_DURATION_MS = 20_000

ID_RE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$")

FORMAT_TO_EXT = {"png": "png", "jpeg": "jpg", "gif": "gif", "webp": "webp"}
FORMAT_TO_MIME = {
    "png": "image/png",
    "jpeg": "image/jpeg",
    "gif": "image/gif",
    "webp": "image/webp",
}
PIL_FORMAT_TO_VOCAB = {"PNG": "png", "JPEG": "jpeg", "GIF": "gif", "WEBP": "webp"}

DEFAULT_S3_ENDPOINT = os.environ.get("S3_ENDPOINT", "http://127.0.0.1:10005")
DEFAULT_S3_BUCKET = os.environ.get("S3_BUCKET", "aim")
DEFAULT_S3_KEY = os.environ.get("S3_ACCESS_KEY", "root")
DEFAULT_S3_SECRET = os.environ.get("S3_SECRET_KEY", "")
DEFAULT_S3_REGION = os.environ.get("S3_REGION", "us-east-1")
DEFAULT_PG_DSN = os.environ.get("AIM_PG_DSN", "")

REPO_ROOT = Path(__file__).resolve().parents[2]
DEFAULT_MANIFEST = REPO_ROOT / "pkg" / "stickerlibrary" / "assets" / "manifest.json"
DEFAULT_ASSETS_DIR = REPO_ROOT / "tools" / "sticker-ops" / "assets"


# --------------------------------------------------------------------------- 数据结构


@dataclass
class StickerPlan:
    asset_id: str
    alt_text: str
    main_path: Path
    thumb_path: Path | None
    fmt: str = ""
    width: int = 0
    height: int = 0
    frames: int = 1
    duration_ms: int = 0
    size: int = 0
    sha256: str = ""
    errors: list[str] = field(default_factory=list)


@dataclass
class PackPlan:
    pack_id: str
    name: str
    src_dir: Path
    stickers: list[StickerPlan] = field(default_factory=list)
    errors: list[str] = field(default_factory=list)
    warnings: list[str] = field(default_factory=list)

    @property
    def ok(self) -> bool:
        return bool(self.stickers) and not self.errors

    @property
    def download_size(self) -> int:
        return sum(s.size for s in self.stickers) + sum(
            (s.thumb_path.stat().st_size if s.thumb_path else 0) for s in self.stickers
        )


# --------------------------------------------------------------------------- 工具函数


def slugify(text: str) -> str:
    """转成服务端合法的 id 片段：字母数字下划线短横。"""
    text = unicodedata.normalize("NFKD", text)
    text = text.encode("ascii", "ignore").decode("ascii").lower()
    text = re.sub(r"[^a-z0-9]+", "_", text).strip("_")
    return re.sub(r"_{2,}", "_", text)


def stable_id(text: str, prefix: str) -> str:
    """非 ASCII 目录名（中文系列名）走这里：稳定且可复现。"""
    digest = hashlib.sha256(text.encode("utf-8")).hexdigest()[:8]
    return f"{prefix}_{digest}"


def natural_key(path: Path):
    return [int(p) if p.isdigit() else p.lower() for p in re.split(r"(\d+)", path.name)]


def is_image(p: Path) -> bool:
    return p.is_file() and p.suffix.lower() in IMG_EXTS


def thumb_stem(name: str) -> tuple[str, bool]:
    """把 xxx_thumb.png 归一为 (xxx, True)。"""
    stem = Path(name).stem
    low = stem.lower()
    for suf in THUMB_SUFFIXES:
        if low.endswith(suf) and len(stem) > len(suf):
            return stem[: -len(suf)], True
    return stem, False


def sniff(path: Path) -> dict:
    """按真实字节读元数据（不信扩展名）。"""
    with Image.open(path) as im:
        fmt = PIL_FORMAT_TO_VOCAB.get((im.format or "").upper(), "")
        if not fmt:
            raise ValueError(f"unsupported image format: {im.format}")
        width, height = im.size
        frames = int(getattr(im, "n_frames", 1) or 1)
        duration = 0
        if frames > 1:
            for i in range(frames):
                try:
                    im.seek(i)
                except EOFError:
                    break
                duration += int(im.info.get("duration", 0) or 0)
    data = path.read_bytes()
    return {
        "fmt": fmt,
        "width": width,
        "height": height,
        "frames": frames,
        "duration_ms": duration,
        "size": len(data),
        "sha256": hashlib.sha256(data).hexdigest(),
    }


def validate(meta: dict, label: str) -> list[str]:
    errs = []
    if meta["size"] <= 0 or meta["size"] > MAX_FILE_BYTES:
        errs.append(f"{label}: 体积 {meta['size']} 字节，超过 2MiB 限制")
    if meta["width"] > MAX_DIMENSION or meta["height"] > MAX_DIMENSION:
        errs.append(f"{label}: {meta['width']}x{meta['height']} 单边超过 {MAX_DIMENSION}px")
    if meta["width"] * meta["height"] > MAX_PIXELS:
        errs.append(f"{label}: {meta['width']}x{meta['height']} 总像素超过 1MP")
    if meta["frames"] > MAX_GIF_FRAMES:
        errs.append(f"{label}: {meta['frames']} 帧，超过 {MAX_GIF_FRAMES} 帧限制")
    if meta["duration_ms"] > MAX_DURATION_MS:
        errs.append(f"{label}: 动图时长 {meta['duration_ms']}ms，超过 20s 限制")
    return errs


def thumb_png_bytes(path: Path | None, main: Path) -> bytes | None:
    """缩略图统一转 PNG（服务端 thumb key 固定 .thumb.png / image/png）。"""
    src = path or main
    if src.suffix.lower() == ".png" and path is not None:
        return src.read_bytes()
    with Image.open(src) as im:
        im.seek(0)
        frame = im.convert("RGBA") if im.mode not in ("RGB", "RGBA") else im.copy()
        buf = BytesIO()
        frame.save(buf, format="PNG", optimize=True)
        return buf.getvalue()


# --------------------------------------------------------------------------- 扫描


def discover_packs(src: Path, pack_id: str | None, name: str | None) -> list[PackPlan]:
    if not src.is_dir():
        raise SystemExit(f"源目录不存在：{src}")

    subdirs = [p for p in sorted(src.iterdir(), key=natural_key) if p.is_dir()]
    has_root_images = any(is_image(p) for p in src.iterdir() if p.is_file())

    if has_root_images and not subdirs:
        pid = pack_id or slugify(src.name) or stable_id(src.name, "pack")
        candidates = [(pid, name or src.name, src)]
    elif has_root_images and subdirs:
        raise SystemExit(
            f"{src} 同时包含图片和子目录，无法判断系列边界；请把系列放在各自子目录里。"
        )
    else:
        candidates = []
        for d in subdirs:
            if not any(is_image(p) for p in d.iterdir() if p.is_file()) and not any(
                is_image(p) for sub in d.iterdir() if sub.is_dir() for p in sub.iterdir()
            ):
                continue
            candidates.append((None, d.name, d))

    plans: list[PackPlan] = []
    for forced_id, display_name, directory in candidates:
        pid = forced_id or slugify(directory.name) or stable_id(directory.name, "pack")
        if name and len(candidates) == 1:
            display_name = name
        if not ID_RE.match(pid):
            pid = stable_id(pid, "pack")
        plans.append(PackPlan(pack_id=pid, name=display_name, src_dir=directory))
    return plans


def map_files(pack: PackPlan, id_from_name: bool, require_thumb: bool) -> None:
    """主图/缩略图配对 -> StickerPlan 列表（asset_id 通过映射文件保持稳定）。"""
    files = [p for p in sorted(pack.src_dir.iterdir(), key=natural_key) if is_image(p)]
    thumb_dirs = [pack.src_dir / d for d in THUMB_DIRS if (pack.src_dir / d).is_dir()]

    thumbs: dict[str, Path] = {}
    mains: list[Path] = []
    for f in files:
        stem, is_thumb = thumb_stem(f.name)
        if is_thumb:
            thumbs[stem] = f
        else:
            mains.append(f)
    for td in thumb_dirs:
        for f in sorted(td.iterdir(), key=natural_key):
            if not is_image(f):
                continue
            stem, _ = thumb_stem(f.name)
            thumbs.setdefault(stem, f)

    if not mains:
        pack.errors.append(f"{pack.src_dir.name}: 没有找到主图（只有缩略图？）")
        return

    mapping_file = pack.src_dir / ".sticker-import.json"
    mapping: dict[str, str] = {}
    if mapping_file.is_file():
        try:
            mapping = json.loads(mapping_file.read_text(encoding="utf-8"))
        except json.JSONDecodeError:
            pack.warnings.append(f"{mapping_file.name} 解析失败，将重新生成 id")

    used: set[str] = set()
    next_idx = 1
    for idx, main in enumerate(mains, start=1):
        key = main.name
        if key in mapping and mapping[key] not in used:
            asset_id = mapping[key]
        elif id_from_name:
            base = slugify(main.stem) or f"{pack.pack_id}_s{idx:02d}"
            asset_id = base if base.startswith(pack.pack_id) else f"{pack.pack_id}_{base}"
        else:
            asset_id = f"{pack.pack_id}_s{next_idx:02d}"
            next_idx += 1
        if not ID_RE.match(asset_id):
            asset_id = f"{pack.pack_id}_s{idx:02d}"
        while asset_id in used:
            asset_id = f"{asset_id}_2"
        used.add(asset_id)
        mapping[key] = asset_id

        thumb = thumbs.get(main.stem)
        if require_thumb and thumb is None:
            pack.errors.append(f"{main.name}: 缺少缩略图（--require-thumb）")
            continue

        sidecar = main.with_suffix(".txt")
        if sidecar.is_file():
            alt = sidecar.read_text(encoding="utf-8").strip()
        else:
            pretty = re.sub(r"[_\-]+", " ", main.stem).strip()
            alt = pretty or f"{pack.name} {idx}"
        alt = alt[:80]

        try:
            meta = sniff(main)
        except Exception as exc:  # noqa: BLE001
            pack.errors.append(f"{main.name}: 读取图片失败 {exc}")
            continue

        errs = validate(meta, main.name)
        if thumb is not None:
            try:
                terr = validate(sniff(thumb), thumb.name)
                meta_thumb_ok = not terr
            except Exception as exc:  # noqa: BLE001
                terr = [f"{thumb.name}: 读取缩略图失败 {exc}"]
                meta_thumb_ok = False
            if not meta_thumb_ok:
                errs.extend(terr)

        plan = StickerPlan(
            asset_id=asset_id,
            alt_text=alt,
            main_path=main,
            thumb_path=None if thumb is None else thumb,
            fmt=meta["fmt"],
            width=meta["width"],
            height=meta["height"],
            frames=meta["frames"],
            duration_ms=meta["duration_ms"],
            size=meta["size"],
            sha256=meta["sha256"],
        )
        if errs:
            plan.errors.extend(errs)
            pack.errors.extend(errs)
        pack.stickers.append(plan)

    if not id_from_name and mapping:
        try:
            mapping_file.write_text(
                json.dumps(mapping, ensure_ascii=False, indent=2, sort_keys=True), encoding="utf-8"
            )
        except OSError as exc:
            pack.warnings.append(f"写 {mapping_file.name} 失败：{exc}")


# --------------------------------------------------------------------------- S3


class ObjectStore:
    def __init__(self, endpoint: str, bucket: str, key: str, secret: str, region: str):
        import boto3
        from botocore.config import Config

        if not secret:
            raise SystemExit("缺少 S3_SECRET_KEY（可用环境变量 S3_SECRET_KEY 提供）")
        self.bucket = bucket
        self.client = boto3.client(
            "s3",
            endpoint_url=endpoint,
            aws_access_key_id=key,
            aws_secret_access_key=secret,
            region_name=region,
            config=Config(signature_version="s3v4", s3={"addressing_style": "path"}),
        )

    def put(self, obj_key: str, body: bytes, content_type: str, sha256: str, force: bool) -> str:
        if not force:
            try:
                head = self.client.head_object(Bucket=self.bucket, Key=obj_key)
                same = (head.get("Metadata", {}).get("sha256") == sha256) and (
                    int(head.get("ContentLength", -1)) == len(body)
                )
                if same:
                    return "skip"
            except Exception:  # noqa: BLE001  - 不存在就走上传
                pass
        self.client.put_object(
            Bucket=self.bucket,
            Key=obj_key,
            Body=body,
            ContentType=content_type,
            Metadata={"sha256": sha256},
        )
        return "put"

    def exists(self, obj_key: str) -> bool:
        try:
            self.client.head_object(Bucket=self.bucket, Key=obj_key)
            return True
        except Exception:  # noqa: BLE001
            return False


# --------------------------------------------------------------------------- DB


PACK_UPSERT = """
insert into im_sticker_pack
(pack_id,name,description,category,cover,version,author,source_url,license,attribution,license_notes,
 commercial_use,modification_allowed,redistribution_allowed,status,download_size,sticker_count,created_at,updated_at)
values (%(pack_id)s,%(name)s,%(description)s,%(category)s,%(cover)s,%(version)s,%(author)s,%(source_url)s,
 %(license)s,%(attribution)s,%(license_notes)s,%(commercial_use)s,%(modification_allowed)s,
 %(redistribution_allowed)s,%(status)s,%(download_size)s,%(sticker_count)s,now(),now())
on conflict (pack_id) do update set
 name=excluded.name, description=excluded.description, category=excluded.category, cover=excluded.cover,
 version=excluded.version, author=excluded.author, source_url=excluded.source_url, license=excluded.license,
 attribution=excluded.attribution, license_notes=excluded.license_notes, commercial_use=excluded.commercial_use,
 modification_allowed=excluded.modification_allowed, redistribution_allowed=excluded.redistribution_allowed,
 status=excluded.status, download_size=excluded.download_size, sticker_count=excluded.sticker_count,
 updated_at=now()
"""

STICKER_UPSERT = """
insert into im_sticker_sticker
(asset_id,pack_id,sticker_id,alt_text,format,sha256,size_bytes,width,height,frame_count,duration_ms,
 sort_order,object_key,thumbnail_object_key,object_verified_at,object_error)
values (%(asset_id)s,%(pack_id)s,%(sticker_id)s,%(alt_text)s,%(format)s,%(sha256)s,%(size_bytes)s,
 %(width)s,%(height)s,%(frame_count)s,%(duration_ms)s,%(sort_order)s,%(object_key)s,
 %(thumbnail_object_key)s,now(),'')
on conflict (asset_id) do update set
 pack_id=excluded.pack_id, sticker_id=excluded.sticker_id, alt_text=excluded.alt_text,
 format=excluded.format, sha256=excluded.sha256, size_bytes=excluded.size_bytes, width=excluded.width,
 height=excluded.height, frame_count=excluded.frame_count, duration_ms=excluded.duration_ms,
 sort_order=excluded.sort_order, object_key=excluded.object_key,
 thumbnail_object_key=excluded.thumbnail_object_key, object_verified_at=now(), object_error=''
"""


def db_connect(dsn: str):
    import psycopg2

    if not dsn:
        raise SystemExit("缺少数据库连接串，请用 --dsn 或环境变量 AIM_PG_DSN 提供")
    conn = psycopg2.connect(dsn)
    conn.autocommit = False
    return conn


# --------------------------------------------------------------------------- manifest


def merge_manifest(path: Path, pack_entry: dict, dry_run: bool) -> str:
    if path.is_file():
        manifest = json.loads(path.read_text(encoding="utf-8"))
    else:
        manifest = {"schema_version": 1, "generated_at": "", "packs": []}
    packs = manifest.setdefault("packs", [])
    for i, existing in enumerate(packs):
        if existing.get("pack_id") == pack_entry["pack_id"]:
            packs[i] = pack_entry
            break
    else:
        packs.append(pack_entry)
    packs.sort(key=lambda p: p.get("pack_id", ""))
    manifest["generated_at"] = datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
    if dry_run:
        return f"[dry-run] 将写入 {path} 的 pack {pack_entry['pack_id']}（{len(pack_entry['stickers'])} 张）"
    path.write_text(
        json.dumps(manifest, ensure_ascii=False, indent=2) + "\n", encoding="utf-8"
    )
    return f"manifest 已更新：{path} -> {pack_entry['pack_id']}"


# --------------------------------------------------------------------------- 主流程


def cmd_scan(args) -> int:
    plans = discover_packs(Path(args.src), args.pack_id, args.name)
    total_bad = 0
    for pack in plans:
        map_files(pack, args.id_from_name, args.require_thumb)
        print(f"\n== {pack.name}  pack_id={pack.pack_id}  目录={pack.src_dir}")
        for s in pack.stickers:
            thumb = s.thumb_path.name if s.thumb_path else "(用主图)"
            flag = "OK " if not s.errors else "BAD"
            print(
                f"  [{flag}] {s.asset_id:<28} {s.fmt:<4} {s.width}x{s.height} "
                f"frames={s.frames:<3} {s.size/1024:6.1f}KB 主图={s.main_path.name} 缩略={thumb}"
            )
            for e in s.errors:
                print(f"        ! {e}")
        for w in pack.warnings:
            print(f"  ~ {w}")
        total_bad += len(pack.errors)
    print(f"\n共 {len(plans)} 个系列，{sum(len(p.stickers) for p in plans)} 张表情，问题 {total_bad} 个")
    return 0 if total_bad == 0 else 1


def cmd_import(args) -> int:
    src = Path(args.src)
    plans = discover_packs(src, args.pack_id, args.name)
    if not plans:
        raise SystemExit("没有发现任何系列目录")

    store = None if args.dry_run else ObjectStore(
        args.s3_endpoint, args.bucket, args.access_key, args.secret_key, args.region
    )
    conn = None if args.dry_run else db_connect(args.dsn)

    total, failed = 0, 0
    for pack in plans:
        map_files(pack, args.id_from_name, args.require_thumb)
        print(f"\n== 导入 {pack.name} (pack_id={pack.pack_id}) ==")
        if not pack.ok:
            failed += 1
            print("  跳过该系列：")
            for e in pack.errors:
                print(f"    ! {e}")
            continue

        copied_dir = None
        if args.copy_assets and not args.dry_run:
            copied_dir = Path(args.assets_dir) / pack.pack_id
            copied_dir.mkdir(parents=True, exist_ok=True)

        sticker_entries: list[dict] = []
        for order, st in enumerate(pack.stickers):
            ext = FORMAT_TO_EXT[st.fmt]
            main_key = f"sticker/official/{pack.pack_id}/{st.asset_id}.{ext}"
            thumb_bytes = thumb_png_bytes(st.thumb_path, st.main_path) if not args.dry_run else None
            thumb_key = (
                f"sticker/official/{pack.pack_id}/{st.asset_id}.thumb.png"
                if (st.thumb_path or args.thumb_for_static)
                else ""
            )

            if args.dry_run:
                print(
                    f"  [dry-run] {st.asset_id}: 上传 {main_key}"
                    + (f" + {thumb_key}" if thumb_key else "（无独立缩略图）")
                )
            else:
                main_bytes = st.main_path.read_bytes()
                store.put(main_key, main_bytes, FORMAT_TO_MIME[st.fmt], st.sha256, args.force)
                if thumb_key:
                    thumb_sha = hashlib.sha256(thumb_bytes).hexdigest()
                    store.put(thumb_key, thumb_bytes, "image/png", thumb_sha, args.force)
                if copied_dir is not None:
                    shutil.copy2(st.main_path, copied_dir / f"{st.asset_id}.{ext}")
                    if thumb_key:
                        (copied_dir / f"{st.asset_id}_thumb.png").write_bytes(thumb_bytes)
            sticker_entries.append(
                {
                    "sticker_id": st.asset_id,
                    "asset_id": st.asset_id,
                    "alt_text": st.alt_text,
                    "format": st.fmt,
                    "file": f"{pack.pack_id}/{st.asset_id}.{ext}",
                    "thumbnail": (
                        f"{pack.pack_id}/{st.asset_id}_thumb.png"
                        if thumb_key
                        else f"{pack.pack_id}/{st.asset_id}.{ext}"
                    ),
                    "sha256": st.sha256,
                    "size": st.size,
                    "width": st.width,
                    "height": st.height,
                    "frame_count": st.frames,
                    "duration_ms": st.duration_ms,
                    "animated": st.frames > 1,
                    "_object_key": main_key,
                    "_thumb_key": thumb_key,
                }
            )
            total += 1

        now = datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
        pack_entry = {
            "pack_id": pack.pack_id,
            "name": pack.name,
            "description": args.description or f"{pack.name}（外部导入）",
            "category": args.category,
            "cover": sticker_entries[0]["file"],
            "version": args.version,
            "author": args.author,
            "source_url": args.source_url,
            "license": args.license,
            "attribution": args.attribution or args.author,
            "license_notes": args.license_notes,
            "commercial_use": args.commercial_use,
            "modification_allowed": args.modification_allowed,
            "redistribution_allowed": args.redistribution_allowed,
            "status": "published",
            "created_at": now,
            "updated_at": now,
            "download_size": pack.download_size,
            "sticker_count": len(sticker_entries),
            "stickers": [
                {k: v for k, v in e.items() if not k.startswith("_")} for e in sticker_entries
            ],
        }

        if not args.dry_run:
            # 先 pack 再 sticker：im_sticker_sticker.pack_id 有外键指向 im_sticker_pack
            with conn.cursor() as cur:
                cur.execute(
                    PACK_UPSERT,
                    {
                        "pack_id": pack.pack_id,
                        "name": pack_entry["name"],
                        "description": pack_entry["description"],
                        "category": pack_entry["category"],
                        "cover": pack_entry["cover"],
                        "version": pack_entry["version"],
                        "author": pack_entry["author"],
                        "source_url": pack_entry["source_url"],
                        "license": pack_entry["license"],
                        "attribution": pack_entry["attribution"],
                        "license_notes": pack_entry["license_notes"],
                        "commercial_use": pack_entry["commercial_use"],
                        "modification_allowed": pack_entry["modification_allowed"],
                        "redistribution_allowed": pack_entry["redistribution_allowed"],
                        "status": "published",
                        "download_size": pack_entry["download_size"],
                        "sticker_count": pack_entry["sticker_count"],
                    },
                )
                for order, entry in enumerate(sticker_entries):
                    cur.execute(
                        STICKER_UPSERT,
                        {
                            "asset_id": entry["asset_id"],
                            "pack_id": pack.pack_id,
                            "sticker_id": entry["sticker_id"],
                            "alt_text": entry["alt_text"],
                            "format": entry["format"],
                            "sha256": entry["sha256"],
                            "size_bytes": entry["size"],
                            "width": entry["width"],
                            "height": entry["height"],
                            "frame_count": entry["frame_count"],
                            "duration_ms": entry["duration_ms"],
                            "sort_order": order,
                            "object_key": entry["_object_key"],
                            "thumbnail_object_key": entry["_thumb_key"],
                        },
                    )
            conn.commit()
            print(f"  DB 已写入 {len(sticker_entries)} 条 im_sticker_sticker + 1 条 im_sticker_pack")

        if args.manifest:
            print("  " + merge_manifest(Path(args.manifest), pack_entry, args.dry_run))

    if conn is not None:
        conn.close()
    print(f"\n完成：{total} 张表情，失败系列 {failed} 个")
    if not args.dry_run:
        print(
            "\n下一步（manifest 内嵌在二进制里，必须重新构建镜像客户端才看得到）：\n"
            "  1) git add pkg/stickerlibrary/assets/manifest.json tools/sticker-ops/assets\n"
            "  2) git commit && git push    # 触发 CI 出镜像\n"
            "  3) 拉新镜像并 docker compose up -d aim-server（启动时 syncCatalog 会再对齐一次目录）"
        )
    return 0 if failed == 0 else 1


def cmd_verify(args) -> int:
    store = ObjectStore(
        args.s3_endpoint, args.bucket, args.access_key, args.secret_key, args.region
    )
    conn = db_connect(args.dsn)
    sql = (
        "select asset_id, object_key, coalesce(thumbnail_object_key,''), sha256 "
        "from im_sticker_sticker"
        + (" where pack_id=%s" if args.pack_id else "")
        + " order by pack_id, sort_order"
    )
    bad = 0
    with conn.cursor() as cur:
        cur.execute(sql, (args.pack_id,) if args.pack_id else ())
        rows = cur.fetchall()
    for asset_id, obj_key, thumb_key, sha in rows:
        problems = []
        if not obj_key:
            problems.append("object_key 为空（还没跑导入）")
        elif not store.exists(obj_key):
            problems.append(f"对象不存在 {obj_key}")
        if thumb_key and not store.exists(thumb_key):
            problems.append(f"缩略图对象不存在 {thumb_key}")
        if problems:
            bad += 1
            print(f"[BAD] {asset_id}: " + "; ".join(problems))
        else:
            print(f"[OK ] {asset_id}  {obj_key}")
    conn.close()
    print(f"\n校验 {len(rows)} 行，问题 {bad} 行")
    return 0 if bad == 0 else 1


def build_parser() -> argparse.ArgumentParser:
    p = argparse.ArgumentParser(
        description="AIM 官方表情包批量入库（对象存储 + PostgreSQL + manifest）",
        formatter_class=argparse.RawDescriptionHelpFormatter,
    )
    sub = p.add_subparsers(dest="cmd", required=True)

    def common(sp):
        sp.add_argument("--src", required=True, help="表情包根目录（每个子目录 = 一个系列）")
        sp.add_argument("--pack-id", help="只有一个系列时，强制指定 pack_id")
        sp.add_argument("--name", help="只有一个系列时，强制指定展示名")
        sp.add_argument("--id-from-name", action="store_true", help="用文件名生成 asset_id（默认用序号）")
        sp.add_argument("--require-thumb", action="store_true", help="缺少缩略图就报错")
        sp.add_argument("--s3-endpoint", default=DEFAULT_S3_ENDPOINT)
        sp.add_argument("--bucket", default=DEFAULT_S3_BUCKET)
        sp.add_argument("--access-key", default=DEFAULT_S3_KEY)
        sp.add_argument("--secret-key", default=DEFAULT_S3_SECRET)
        sp.add_argument("--region", default=DEFAULT_S3_REGION)
        sp.add_argument("--dsn", default=DEFAULT_PG_DSN, help="PostgreSQL DSN")

    sp_scan = sub.add_parser("scan", help="只扫描并打印配对/校验结果")
    common(sp_scan)
    sp_scan.set_defaults(func=cmd_scan)

    sp_imp = sub.add_parser("import", help="上传对象 + 写库 + 更新 manifest")
    common(sp_imp)
    sp_imp.add_argument("--dry-run", action="store_true", help="只打印计划，不写任何东西")
    sp_imp.add_argument("--force", action="store_true", help="忽略已有对象，强制重传")
    sp_imp.add_argument("--manifest", default=str(DEFAULT_MANIFEST), help="manifest.json 路径")
    sp_imp.add_argument("--no-manifest", action="store_true", help="不改 manifest")
    sp_imp.add_argument("--assets-dir", default=str(DEFAULT_ASSETS_DIR), help="素材复制目标目录")
    sp_imp.add_argument("--no-copy-assets", action="store_true", help="不复制素材进仓库")
    sp_imp.add_argument("--thumb-for-static", action="store_true", help="静态图也生成独立缩略图对象")
    sp_imp.add_argument("--category", default="imported")
    sp_imp.add_argument("--author", default="AIM Sticker Studio")
    sp_imp.add_argument("--version", type=int, default=1)
    sp_imp.add_argument("--description", default="")
    sp_imp.add_argument("--source-url", default="")
    sp_imp.add_argument("--license", default="")
    sp_imp.add_argument("--attribution", default="")
    sp_imp.add_argument("--license-notes", default="")
    sp_imp.add_argument("--commercial-use", action="store_true")
    sp_imp.add_argument("--modification-allowed", action="store_true")
    sp_imp.add_argument("--redistribution-allowed", action="store_true")
    sp_imp.set_defaults(func=cmd_import)

    sp_ver = sub.add_parser("verify", help="校验库里对象是否存在")
    sp_ver.add_argument("--pack-id")
    sp_ver.add_argument("--s3-endpoint", default=DEFAULT_S3_ENDPOINT)
    sp_ver.add_argument("--bucket", default=DEFAULT_S3_BUCKET)
    sp_ver.add_argument("--access-key", default=DEFAULT_S3_KEY)
    sp_ver.add_argument("--secret-key", default=DEFAULT_S3_SECRET)
    sp_ver.add_argument("--region", default=DEFAULT_S3_REGION)
    sp_ver.add_argument("--dsn", default=DEFAULT_PG_DSN)
    sp_ver.set_defaults(func=cmd_verify)

    return p


def main() -> int:
    args = build_parser().parse_args()
    if args.cmd == "import":
        if getattr(args, "no_manifest", False):
            args.manifest = ""
        args.copy_assets = not getattr(args, "no_copy_assets", False)
    return args.func(args)


if __name__ == "__main__":
    sys.exit(main())