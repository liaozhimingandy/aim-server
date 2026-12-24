#!/usr/bin/env python3
"""Generate AIM original sticker library (CC BY 4.0) and manifest.

All artwork is generated procedurally from simple vector-like shapes, so the
repository carries a clear original-author license and no third-party assets.
Run: python generate_assets.py
"""
from __future__ import annotations

import hashlib
import json
import math
import os
from datetime import datetime, timezone
from pathlib import Path
from PIL import Image, ImageDraw

OUT = Path(__file__).resolve().parent
SIZE = 256
SCALE = 3

PACKS = [
    {
        "pack_id": "aim_daily_01", "name": "小团子·日常", "description": "日常交流的圆滚滚小团子", "category": "daily",
        "format": "png", "anim": False, "color": (255, 179, 71), "kind": "blob",
        "items": ["你好", "谢谢", "好的", "收到", "早安", "晚安", "加油", "再见", "微笑", "惊讶", "鼓掌", "喝茶", "送花", "点赞", "抱拳", "疑问"],
    },
    {
        "pack_id": "aim_mood_01", "name": "小团子·情绪", "description": "把心情画在脸上", "category": "mood",
        "format": "png", "anim": False, "color": (255, 126, 156), "kind": "blob",
        "items": ["开心", "大笑", "哭泣", "生气", "委屈", "害羞", "无语", "犯困", "震惊", "思考", "放松", "期待", "慌张", "得意", "叹气", "喜欢"],
    },
    {
        "pack_id": "aim_work_01", "name": "小团子·职场", "description": "工作沟通轻量表达", "category": "work",
        "format": "webp", "anim": False, "color": (112, 161, 255), "kind": "blob",
        "items": ["收到", "开会", "写文档", "发版", "摸鱼", "加班", "请求协助", "已完成", "等评审", "喝咖啡", "辛苦了", "暂停", "上线成功", "缺数据", "待确认", "下班"],
    },
    {
        "pack_id": "aim_pets_01", "name": "萌宠小队", "description": "猫猫狗狗兔兔和小熊", "category": "animals",
        "format": "png", "anim": False, "color": (139, 201, 152), "kind": "pets",
        "items": ["猫猫", "狗狗", "兔兔", "小熊", "小猫开心", "小狗摇尾", "兔兔比心", "小熊抱抱", "猫猫困困", "狗狗疑问", "兔兔惊讶", "小熊加油", "猫猫点赞", "狗狗收到", "兔兔晚安", "小熊挥手"],
    },
    {
        "pack_id": "aim_festival_01", "name": "节日祝福", "description": "节日与纪念日祝福", "category": "festival",
        "format": "png", "anim": False, "color": (255, 107, 107), "kind": "festival",
        "items": ["新年快乐", "新春大吉", "元宵团圆", "情人节快乐", "端午安康", "中秋快乐", "国庆快乐", "圣诞快乐", "生日快乐", "毕业快乐", "感恩有你", "万事如意", "红包拿来", "烟花", "月饼", "礼物"],
    },
    {
        "pack_id": "aim_anim_gif_01", "name": "团子律动·GIF", "description": "弹跳挥手动态表情 GIF", "category": "daily",
        "format": "gif", "anim": True, "color": (126, 217, 255), "kind": "anim",
        "items": ["挥手", "点头", "蹦跳", "转圈", "眨眼", "鼓掌", "比心", "加油", "跳舞", "摇尾巴", "点赞", "送花", "晚安", "开心", "疑问", "再见"],
    },
    {
        "pack_id": "aim_anim_webp_01", "name": "团子律动·WebP", "description": "动态 WebP 表情", "category": "animals",
        "format": "webp", "anim": True, "color": (183, 156, 255), "kind": "anim",
        "items": ["探头", "欢呼", "摇摆", "比耶", "冒泡", "弹跳", "转圈", "挥手", "点赞", "眨眼", "鼓掌", "比心", "加油", "晚安", "送花", "再见"],
    },
]

ALT_EXAMPLES = {
    "你好": "打招呼", "谢谢": "感谢", "好的": "同意", "收到": "确认收到", "早安": "早上好", "晚安": "晚安",
    "加油": "鼓励加油", "再见": "告别", "微笑": "微笑", "惊讶": "惊讶", "鼓掌": "鼓掌", "喝茶": "喝茶",
    "送花": "送花", "点赞": "点赞", "抱拳": "抱拳", "疑问": "疑问", "开心": "开心", "大笑": "大笑",
    "哭泣": "哭泣", "生气": "生气", "委屈": "委屈", "害羞": "害羞", "无语": "无语", "犯困": "犯困",
    "震惊": "震惊", "思考": "思考", "放松": "放松", "期待": "期待", "慌张": "慌张", "得意": "得意",
    "叹气": "叹气", "喜欢": "喜欢",
}


def mix(c1, c2, t):
    return tuple(int(c1[i] * (1 - t) + c2[i] * t) for i in range(3))


def draw_blob(img, color, expr, frame=0, total=1, kind="blob"):
    d = ImageDraw.Draw(img)
    W = SIZE * SCALE
    cx, cy = W // 2, W // 2
    phase = (frame / max(total, 1)) * math.pi * 2
    bounce = int(math.sin(phase) * 10 * SCALE) if total > 1 else 0
    cy += bounce
    r = int(92 * SCALE)
    dark = mix(color, (35, 35, 55), 0.72)
    light = mix(color, (255, 255, 255), 0.45)
    blush = mix(color, (255, 80, 120), 0.65)

    # shadow
    d.ellipse((cx - r * 0.78, int(SIZE * SCALE * 0.82), cx + r * 0.78, int(SIZE * SCALE * 0.91)), fill=(30, 30, 45, 38))

    if kind == "pets":
        # ears by index
        idx = int(expr) if isinstance(expr, int) else 0
        ear_color = dark
        if idx % 4 in (0, 1):  # cat/dog triangles
            d.polygon([(cx - r * 0.72, cy - r * 0.62), (cx - r * 0.48, cy - r * 1.18), (cx - r * 0.1, cy - r * 0.82)], fill=ear_color)
            d.polygon([(cx + r * 0.72, cy - r * 0.62), (cx + r * 0.48, cy - r * 1.18), (cx + r * 0.1, cy - r * 0.82)], fill=ear_color)
        else:  # bunny/bear round ears
            er = r * (0.28 if idx % 4 == 2 else 0.34)
            d.ellipse((cx - r * 0.75 - er, cy - r * 1.05 - er, cx - r * 0.75 + er, cy - r * 1.05 + er), fill=ear_color)
            d.ellipse((cx + r * 0.75 - er, cy - r * 1.05 - er, cx + r * 0.75 + er, cy - r * 1.05 + er), fill=ear_color)

    # body
    d.ellipse((cx - r, cy - r, cx + r, cy + r), fill=color)
    d.ellipse((cx - r * 0.78, cy - r * 0.86, cx + r * 0.15, cy - r * 0.15), fill=light)

    # cheeks
    d.ellipse((cx - r * 0.74, cy + r * 0.05, cx - r * 0.38, cy + r * 0.3), fill=blush)
    d.ellipse((cx + r * 0.38, cy + r * 0.05, cx + r * 0.74, cy + r * 0.3), fill=blush)

    # eyes
    ey = cy - r * 0.18
    ex = r * 0.36
    er = r * 0.115
    blink = total > 1 and frame in (2, 3)
    if blink:
        d.line((cx - ex - er, ey, cx - ex + er, ey), fill=dark, width=max(2, int(3 * SCALE)))
        d.line((cx + ex - er, ey, cx + ex + er, ey), fill=dark, width=max(2, int(3 * SCALE)))
    else:
        d.ellipse((cx - ex - er, ey - er * 1.25, cx - ex + er, ey + er * 1.25), fill=dark)
        d.ellipse((cx + ex - er, ey - er * 1.25, cx + ex + er, ey + er * 1.25), fill=dark)
        d.ellipse((cx - ex - er * 0.35, ey - er * 0.8, cx - ex + er * 0.25, ey - er * 0.2), fill=(255, 255, 255))
        d.ellipse((cx + ex - er * 0.35, ey - er * 0.8, cx + ex + er * 0.25, ey - er * 0.2), fill=(255, 255, 255))

    # mouth by simple mood mapping
    my = cy + r * 0.2
    mw = r * 0.3
    if expr in ("大笑", "开心", "欢呼", "喜欢", "比心", "送花", "上线成功", "已完成"):
        d.chord((cx - mw, my - mw * 0.35, cx + mw, my + mw * 0.95), 0, 180, fill=(110, 40, 55))
        d.arc((cx - mw, my - mw * 0.2, cx + mw, my + mw * 0.8), 0, 180, fill=(255, 255, 255), width=max(2, int(2.5 * SCALE)))
    elif expr in ("哭泣", "委屈", "叹气", "加班", "缺数据"):
        d.arc((cx - mw, my - mw * 0.7, cx + mw, my + mw * 0.35), 0, 180, fill=dark, width=max(2, int(3 * SCALE)))
        # tears
        d.ellipse((cx - ex - er * 0.6, ey + r * 0.18, cx - ex + er * 0.6, ey + r * 0.42), fill=(95, 180, 255))
    elif expr in ("生气", "震惊", "慌张", "疑问", "惊讶"):
        d.ellipse((cx - mw * 0.42, my - mw * 0.2, cx + mw * 0.42, my + mw * 0.5), fill=(110, 40, 55))
    elif expr in ("犯困", "晚安"):
        d.arc((cx - mw * 0.55, my - mw * 0.2, cx + mw * 0.55, my + mw * 0.45), 0, 180, fill=dark, width=max(2, int(3 * SCALE)))
        # zzz
        zx, zy, zs = cx + r * 0.55, cy - r * 0.95, int(9 * SCALE)
        for k in range(3):
            x = zx + k * int(10 * SCALE)
            y = zy - k * int(12 * SCALE)
            d.line((x, y, x + zs, y), fill=(95, 120, 200), width=max(2, int(2.5 * SCALE)))
            d.line((x + zs, y, x, y + zs), fill=(95, 120, 200), width=max(2, int(2.5 * SCALE)))
            d.line((x, y + zs, x + zs, y + zs), fill=(95, 120, 200), width=max(2, int(2.5 * SCALE)))
    else:
        d.arc((cx - mw, my - mw * 0.45, cx + mw, my + mw * 0.65), 15, 165, fill=dark, width=max(2, int(3 * SCALE)))

    # small accessories indicating actions
    if expr in ("点赞", "鼓掌", "加油", "抱拳", "挥手", "点头", "欢呼", "比耶"):
        hand = cx - r * 0.88
        d.ellipse((hand - r * 0.2, cy - r * 0.05, hand + r * 0.24, cy + r * 0.32), fill=light, outline=dark, width=max(2, int(2 * SCALE)))
    if expr in ("比心", "喜欢", "送花"):
        hx, hy = cx + r * 0.62, cy - r * 0.7
        hr = r * 0.15
        d.ellipse((hx - hr, hy - hr, hx + hr, hy + hr), fill=(255, 80, 110))
        d.ellipse((hx - hr * 0.1, hy - hr, hx + hr * 1.9, hy + hr), fill=(255, 80, 110))
        d.polygon([(hx - hr * 0.9, hy + hr * 0.35), (hx + hr * 1.8, hy + hr * 0.35), (hx + hr * 0.45, hy + hr * 2.0)], fill=(255, 80, 110))
    if expr in ("疑问", "思考", "缺数据", "待确认"):
        qx, qy = cx + r * 0.65, cy - r * 0.85
        d.arc((qx - 14 * SCALE, qy - 14 * SCALE, qx + 14 * SCALE, qy + 14 * SCALE), 150, 40, fill=(95, 90, 160), width=max(2, int(3 * SCALE)))
        d.ellipse((qx - 3 * SCALE, qy + 16 * SCALE, qx + 3 * SCALE, qy + 22 * SCALE), fill=(95, 90, 160))
    if expr in ("喝茶", "喝咖啡", "摸鱼", "写完", "写文档"):
        # cup
        x0, y0 = cx + r * 0.62, cy + r * 0.18
        d.rounded_rectangle((x0, y0, x0 + r * 0.34, y0 + r * 0.26), radius=6 * SCALE, fill=(255, 255, 255), outline=dark, width=max(2, int(2 * SCALE)))
        d.arc((x0 + r * 0.24, y0 + r * 0.05, x0 + r * 0.46, y0 + r * 0.22), -80, 80, fill=dark, width=max(2, int(2 * SCALE)))
    if expr in ("红包拿来", "礼物", "生日", "中秋", "月饼"):
        x0, y0 = cx + r * 0.55, cy + r * 0.12
        d.rounded_rectangle((x0, y0, x0 + r * 0.42, y0 + r * 0.34), radius=5 * SCALE, fill=(235, 80, 90), outline=(140, 30, 40), width=max(2, int(2 * SCALE)))
        d.line((x0 + r * 0.21, y0, x0 + r * 0.21, y0 + r * 0.34), fill=(255, 215, 110), width=max(2, int(2 * SCALE)))
        d.line((x0, y0 + r * 0.17, x0 + r * 0.42, y0 + r * 0.17), fill=(255, 215, 110), width=max(2, int(2 * SCALE)))
    if expr in ("庆祝", "烟花", "上线成功", "发版", "欢呼", "完成"):
        for k in range(6):
            a = k * math.pi / 3
            x1 = cx + r * 1.05 * math.cos(a)
            y1 = cy - r * 1.05 * math.sin(a)
            d.line((cx + r * 0.72 * math.cos(a), cy - r * 0.72 * math.sin(a), x1, y1), fill=(255, 190, 80), width=max(2, int(3 * SCALE)))


def render_frame(color, expr, kind, frame=0, total=1):
    im = Image.new("RGBA", (SIZE * SCALE, SIZE * SCALE), (0, 0, 0, 0))
    draw_blob(im, color, expr, frame=frame, total=total, kind=kind)
    return im.resize((SIZE, SIZE), Image.Resampling.LANCZOS)


def sha256(path: Path) -> str:
    h = hashlib.sha256()
    with path.open("rb") as f:
        for chunk in iter(lambda: f.read(65536), b""):
            h.update(chunk)
    return h.hexdigest()


def main():
    now = datetime.now(timezone.utc).replace(microsecond=0).isoformat().replace("+00:00", "Z")
    packs = []
    for p in PACKS:
        pack_dir = OUT / p["pack_id"]
        pack_dir.mkdir(parents=True, exist_ok=True)
        stickers = []
        idx = 0
        for name in p["items"]:
            idx += 1
            sid = f"{p['pack_id']}_s{idx:02d}"
            alt = name
            expr = name
            kind = p["kind"]
            if kind == "pets":
                # rotate pet species for visual variety
                pet_idx = (idx - 1) % 4
                kind_draw = "pets"
                # draw pet marker through expr index not supported; use pet-specific accessory only
            else:
                kind_draw = kind
            if p["anim"]:
                frames = []
                total = 8
                for f in range(total):
                    im = render_frame(p["color"], expr, "anim", frame=f, total=total)
                    frames.append(im)
                if p["format"] == "gif":
                    filename = f"{sid}.gif"
                    frames[0].save(OUT / p["pack_id"] / filename, save_all=True, append_images=frames[1:], duration=110, loop=0, disposal=2)
                    thumb_name = f"{sid}_thumb.png"
                    frames[0].save(OUT / p["pack_id"] / thumb_name, format="PNG")
                else:
                    filename = f"{sid}.webp"
                    frames[0].save(OUT / p["pack_id"] / filename, save_all=True, append_images=frames[1:], duration=110, loop=0, quality=72, method=4)
                    thumb_name = f"{sid}_thumb.png"
                    frames[0].save(OUT / p["pack_id"] / thumb_name, format="PNG")
                frames_count = total
                duration_ms = total * 110
                fmt = "gif" if p["format"] == "gif" else "webp_animated"
                thumb = f"{p['pack_id']}/{thumb_name}"
            else:
                im = render_frame(p["color"], expr, kind_draw)
                ext = p["format"]
                filename = f"{sid}.{ext}"
                if ext == "webp":
                    im.save(OUT / p["pack_id"] / filename, format="WEBP", quality=86, method=4)
                else:
                    im.save(OUT / p["pack_id"] / filename, format="PNG", optimize=True)
                frames_count = 1
                duration_ms = 0
                fmt = "webp" if ext == "webp" else "png"
                thumb = f"{p['pack_id']}/{filename}"
            apath = OUT / p["pack_id"] / filename
            stickers.append({
                "sticker_id": sid,
                "asset_id": sid,
                "alt_text": alt,
                "format": fmt,
                "file": f"{p['pack_id']}/{filename}",
                "thumbnail": thumb,
                "sha256": sha256(apath),
                "size": apath.stat().st_size,
                "width": SIZE,
                "height": SIZE,
                "frame_count": frames_count,
                "duration_ms": duration_ms,
            })
        # cover = first sticker
        first = stickers[0]
        packs.append({
            "pack_id": p["pack_id"],
            "name": p["name"],
            "description": p["description"],
            "category": p["category"],
            "cover": first["thumbnail"],
            "version": 1,
            "author": "AIM Sticker Studio",
            "source_url": "https://aim.example/stickers/original",
            "license": "CC BY 4.0",
            "attribution": "AIM Sticker Studio original procedurally generated artwork",
            "commercial_use": True,
            "modification_allowed": True,
            "redistribution_allowed": True,
            "license_notes": "Original artwork created for AIM; CC BY 4.0 allows commercial use, modification and redistribution with attribution.",
            "status": "published",
            "created_at": now,
            "updated_at": now,
            "download_size": sum(s["size"] for s in stickers),
            "sticker_count": len(stickers),
            "stickers": stickers,
        })
    manifest = {"schema_version": 1, "generated_at": now, "packs": packs}
    (OUT / "manifest.json").write_text(json.dumps(manifest, ensure_ascii=False, indent=2), encoding="utf-8")
    print(f"generated {len(packs)} packs, {sum(len(p['stickers']) for p in packs)} stickers")


if __name__ == "__main__":
    main()