#!/usr/bin/env python3
"""
TinyLab .codex-pet 确定性图像处理流水线 (Pillow)

子命令：
  extract-ref    从原始 spritesheet 提取标准参考帧并统计原版身高/脚底基线
  chroma-key     对纯色背景（默认 #FF00FF 洋红）执行洪泛色键抠图、去紫边与 alpha==0 RGB 清零
  split-strip    将横排/网格原稿按连通投影或等分网格切分为单帧透明 PNG
  pack-row       按统一身高与脚底基线将单帧序列打包为标准行条 PNG
  assemble-sheet 将多条行条拼装为标准整除网格图集（PNG/WebP）
  contact-sheet  生成带棋盘格、红/青网格线、脚底基准线与行标签的 QA Contact Sheet
"""

from __future__ import annotations

import argparse
import json
import math
import os
import sys
from collections import deque
from pathlib import Path
from typing import Dict, List, Optional, Tuple

from PIL import Image, ImageDraw, ImageFont


# ---------------------------------------------------------------------------
# 基础像素与检查工具
# ---------------------------------------------------------------------------


def parse_hex_color(s: str) -> Tuple[int, int, int]:
    """解析 #RRGGBB 或 R,G,B 颜色字符串。"""
    s = s.strip()
    if s.startswith("#"):
        h = s[1:]
        if len(h) == 3:
            h = "".join(ch * 2 for ch in h)
        if len(h) != 6:
            raise ValueError(f"无效颜色格式: {s}")
        return int(h[0:2], 16), int(h[2:4], 16), int(h[4:6], 16)
    parts = [p.strip() for p in s.split(",")]
    if len(parts) == 3:
        return int(parts[0]), int(parts[1]), int(parts[2])
    raise ValueError(f"无效颜色格式: {s}")


def clear_transparent_rgb(img: Image.Image) -> int:
    """将所有 alpha == 0 的像素 RGB 强制清零为 (0,0,0,0)，返回清理的像素数。"""
    rgba = img.convert("RGBA")
    px = rgba.load()
    w, h = rgba.size
    cleared = 0
    for y in range(h):
        for x in range(w):
            r, g, b, a = px[x, y]
            if a == 0 and (r != 0 or g != 0 or b != 0):
                px[x, y] = (0, 0, 0, 0)
                cleared += 1
    img.paste(rgba)
    return cleared


def clean_rgba_image(img: Image.Image) -> Tuple[Image.Image, int]:
    """返回一份已清零透明像素 RGB 的 RGBA 拷贝及清理像素数。"""
    rgba = img.convert("RGBA").copy()
    px = rgba.load()
    w, h = rgba.size
    cleared = 0
    for y in range(h):
        for x in range(w):
            r, g, b, a = px[x, y]
            if a == 0 and (r or g or b):
                px[x, y] = (0, 0, 0, 0)
                cleared += 1
    return rgba, cleared


def alpha_bbox(img: Image.Image, alpha_thresh: int = 16) -> Optional[Tuple[int, int, int, int]]:
    """按 alpha 阈值计算非透明像素包围盒 (x0, y0, x1_excl, y1_excl)。"""
    rgba = img.convert("RGBA")
    alpha = rgba.getchannel("A")
    mask = alpha.point(lambda a: 255 if a >= alpha_thresh else 0)
    return mask.getbbox()


def make_checkerboard(w: int, h: int, tile: int = 12,
                      c1: Tuple[int, int, int, int] = (232, 236, 242, 255),
                      c2: Tuple[int, int, int, int] = (200, 206, 216, 255)) -> Image.Image:
    """生成用于透明度检验的棋盘格背景。"""
    bg = Image.new("RGBA", (w, h), c1)
    draw = ImageDraw.Draw(bg)
    for y in range(0, h, tile):
        for x in range(0, w, tile):
            if ((x // tile) + (y // tile)) % 2 == 1:
                draw.rectangle([x, y, min(w - 1, x + tile - 1), min(h - 1, y + tile - 1)], fill=c2)
    return bg


def color_distance(r: int, g: int, b: int, kr: int, kg: int, kb: int) -> float:
    return math.sqrt((r - kr) ** 2 + (g - kg) ** 2 + (b - kb) ** 2)


def magenta_score(r: int, g: int, b: int) -> float:
    """洋红纯度评分 [0..1]；仅对高 R/B 且低 G 的真洋红背景高分，避免误伤粉白玫瑰发饰。"""
    if r < 110 or b < 110:
        return 0.0
    min_rb = min(r, b)
    dominance = min_rb - g
    if dominance <= 42:
        return 0.0
    balance = abs(r - b)
    if balance > 95:
        return 0.0
    return max(0.0, min(1.0, (dominance - 42) / 138.0))


def is_border_key_pixel(r: int, g: int, b: int, key_rgb: Tuple[int, int, int],
                        tol: float, use_magenta_mode: bool) -> bool:
    if use_magenta_mode:
        # 洪泛背景：同时接受色距阈值内或中高纯度洋红像素（包容 JPEG/抗锯齿色偏）
        return color_distance(r, g, b, *key_rgb) <= tol or magenta_score(r, g, b) >= 0.42
    return color_distance(r, g, b, *key_rgb) <= tol


def remove_small_components(rgba: Image.Image, min_pixels: int = 24, alpha_thresh: int = 20) -> int:
    """移除完全孤立的小噪点连通域（8 邻域），返回移除的像素总数。"""
    if min_pixels <= 0:
        return 0
    w, h = rgba.size
    px = rgba.load()
    visited = bytearray(w * h)
    removed = 0

    for sy in range(h):
        row_off = sy * w
        for sx in range(w):
            idx = row_off + sx
            if visited[idx]:
                continue
            if px[sx, sy][3] < alpha_thresh:
                visited[idx] = 1
                continue
            comp: List[Tuple[int, int]] = []
            q = deque([(sx, sy)])
            visited[idx] = 1
            while q:
                x, y = q.popleft()
                comp.append((x, y))
                for dy in (-1, 0, 1):
                    ny = y + dy
                    if ny < 0 or ny >= h:
                        continue
                    nrow = ny * w
                    for dx in (-1, 0, 1):
                        if dx == 0 and dy == 0:
                            continue
                        nx = x + dx
                        if nx < 0 or nx >= w:
                            continue
                        nidx = nrow + nx
                        if not visited[nidx]:
                            if px[nx, ny][3] >= alpha_thresh:
                                visited[nidx] = 1
                                q.append((nx, ny))
                            else:
                                visited[nidx] = 1
            if len(comp) < min_pixels:
                for x, y in comp:
                    px[x, y] = (0, 0, 0, 0)
                    removed += 1
    return removed


def detect_background_color(img: Image.Image) -> Tuple[int, int, int]:
    """从图像四角 8x8 区域取中位数采样背景色。"""
    rgba = img.convert("RGBA")
    w, h = rgba.size
    px = rgba.load()
    samples: List[Tuple[int, int, int]] = []
    patch = min(8, w, h)
    corners = [(0, 0), (w - patch, 0), (0, h - patch), (w - patch, h - patch)]
    for cx, cy in corners:
        for y in range(cy, cy + patch):
            for x in range(cx, cx + patch):
                r, g, b, a = px[x, y]
                if a > 200:
                    samples.append((r, g, b))
    if not samples:
        return (255, 0, 255)
    rs = sorted(s[0] for s in samples)
    gs = sorted(s[1] for s in samples)
    bs = sorted(s[2] for s in samples)
    mid = len(samples) // 2
    return (rs[mid], gs[mid], bs[mid])


def despilled_pixel(r: int, g: int, b: int, strength: float = 1.0) -> Tuple[int, int, int]:
    """对洋红边缘溢色像素做去紫边（压低超出 G 与局部平均的 R/B 溢色分量）。"""
    min_rb = min(r, b)
    if min_rb > g:
        excess = int((min_rb - g) * strength)
        nr = max(0, r - excess)
        nb = max(0, b - excess)
        return nr, g, nb
    return r, g, b


# ---------------------------------------------------------------------------
# 子命令 1: extract-ref
# ---------------------------------------------------------------------------


def cmd_extract_ref(args: argparse.Namespace) -> None:
    inp = Path(args.input)
    out_dir = Path(args.out_dir)
    out_dir.mkdir(parents=True, exist_ok=True)
    fw, fh = args.frame_w, args.frame_h

    sheet = Image.open(inp).convert("RGBA")
    sw, sh = sheet.size
    if sw % fw != 0 or sh % fh != 0:
        raise SystemExit(f"原图尺寸 {sw}x{sh} 不能被帧尺寸 {fw}x{fh} 整除")
    cols, rows = sw // fw, sh // fh

    def crop_cell(r: int, c: int) -> Image.Image:
        box = (c * fw, r * fh, (c + 1) * fw, (r + 1) * fh)
        cell, _ = clean_rgba_image(sheet.crop(box))
        return cell

    picks = {
        "idle-0": (0, 0),
        "idle-1": (0, 1),
        "running-right-0": (1, 0),
        "running-right-1": (1, 1),
        "running-right-2": (1, 2),
        "running-right-4": (1, 4),
        "running-left-0": (2, 0),
        "waving-1": (3, 1),
        "jumping-2": (4, 2),
    }
    saved: Dict[str, str] = {}
    for name, (r, c) in picks.items():
        if r < rows and c < cols:
            im = crop_cell(r, c)
            p = out_dir / f"{name}.png"
            im.save(p)
            saved[name] = p.as_posix()

    # 合成一张白底参考拼接图（idle-0、running-right-0、running-right-2、jumping-2）
    comp_items = [crop_cell(0, 0), crop_cell(1, 0), crop_cell(1, 2), crop_cell(4, 2)]
    pad = 24
    comp = Image.new("RGBA", (len(comp_items) * fw + (len(comp_items) + 1) * pad, fh + pad * 2), (255, 255, 255, 255))
    for i, item in enumerate(comp_items):
        comp.alpha_composite(item, (pad + i * (fw + pad), pad))
    comp_path = out_dir / "ref-composite-white.png"
    comp.convert("RGB").save(comp_path)

    # 统计原版各行身高与脚底留白（供后续统一缩放比例）
    row_names = ["idle", "running-right", "running-left", "waving", "jumping", "failed", "waiting", "running", "review"]
    row_counts = [6, 8, 8, 4, 5, 8, 6, 6, 6]
    metrics = {"sheetSize": [sw, sh], "frameSize": [fw, fh], "cols": cols, "rows": rows, "rowStats": {}}
    all_heights: List[int] = []
    all_bottom_pads: List[int] = []
    for r in range(min(rows, len(row_names))):
        cnt = min(cols, row_counts[r])
        hs, ws, bpads = [], [], []
        for c in range(cnt):
            cell = crop_cell(r, c)
            bb = alpha_bbox(cell, 16)
            if bb:
                bw = bb[2] - bb[0]
                bh = bb[3] - bb[1]
                bpad = fh - bb[3]
                ws.append(bw)
                hs.append(bh)
                bpads.append(bpad)
                if r in (0, 1, 2, 3, 6, 7, 8):
                    all_heights.append(bh)
                    all_bottom_pads.append(bpad)
        metrics["rowStats"][row_names[r]] = {
            "frames": cnt,
            "avgWidth": round(sum(ws) / len(ws), 1) if ws else 0,
            "avgHeight": round(sum(hs) / len(hs), 1) if hs else 0,
            "minHeight": min(hs) if hs else 0,
            "maxHeight": max(hs) if hs else 0,
            "avgBottomPad": round(sum(bpads) / len(bpads), 1) if bpads else 0,
        }
    metrics["standingAvgHeight"] = round(sum(all_heights) / len(all_heights), 1) if all_heights else 0
    metrics["standingAvgBottomPad"] = round(sum(all_bottom_pads) / len(all_bottom_pads), 1) if all_bottom_pads else 0

    metrics_path = out_dir / "original-metrics.json"
    metrics_path.write_text(json.dumps(metrics, indent=2, ensure_ascii=False), encoding="utf-8")
    print(json.dumps({"saved": saved, "composite": comp_path.as_posix(), "metrics": metrics_path.as_posix(),
                      "standingAvgHeight": metrics["standingAvgHeight"],
                      "standingAvgBottomPad": metrics["standingAvgBottomPad"]}, ensure_ascii=False, indent=2))


# ---------------------------------------------------------------------------
# 子命令 2: chroma-key
# ---------------------------------------------------------------------------


def chroma_key_image(
    src_img: Image.Image,
    key_color: str = "auto",
    tol: float = 115.0,
    hole_score: float = 0.30,
    despill: bool = True,
    min_component: int = 24,
    edge_feather: float = 0.30,
) -> Tuple[Image.Image, Dict[str, object]]:
    """
    执行基于边缘洪泛 + 高纯度内部封闭空隙清理 + 边缘局部去紫边的确定性抠图，
    并强制清零所有 alpha == 0 像素 RGB。
    """
    rgba = src_img.convert("RGBA").copy()
    w, h = rgba.size
    px = rgba.load()

    if key_color.lower() == "auto":
        key_rgb = detect_background_color(rgba)
    else:
        key_rgb = parse_hex_color(key_color)
    use_magenta = (key_rgb[0] > 180 and key_rgb[2] > 180 and key_rgb[1] < 100)

    # 1) 从四条边框出发洪泛标记外部背景像素
    bg_mask = bytearray(w * h)
    q = deque()

    def try_seed(x: int, y: int) -> None:
        idx = y * w + x
        if bg_mask[idx]:
            return
        r, g, b, a = px[x, y]
        if a < 16 or is_border_key_pixel(r, g, b, key_rgb, tol, use_magenta):
            bg_mask[idx] = 1
            q.append((x, y))

    for x in range(w):
        try_seed(x, 0)
        try_seed(x, h - 1)
    for y in range(h):
        try_seed(0, y)
        try_seed(w - 1, y)

    while q:
        x, y = q.popleft()
        for nx, ny in ((x - 1, y), (x + 1, y), (x, y - 1), (x, y + 1)):
            if 0 <= nx < w and 0 <= ny < h:
                nidx = ny * w + nx
                if not bg_mask[nidx]:
                    r, g, b, a = px[nx, ny]
                    if a < 16 or is_border_key_pixel(r, g, b, key_rgb, tol, use_magenta):
                        bg_mask[nidx] = 1
                        q.append((nx, ny))

    # 2) 清理内部封闭的高纯度背景孔洞（如裙摆/手臂/阳伞柄之间的缝隙）
    hole_removed = 0
    for y in range(h):
        row = y * w
        for x in range(w):
            idx = row + x
            if bg_mask[idx]:
                continue
            r, g, b, a = px[x, y]
            if a == 0:
                bg_mask[idx] = 1
                continue
            if use_magenta:
                if magenta_score(r, g, b) >= hole_score:
                    bg_mask[idx] = 1
                    hole_removed += 1
            else:
                if color_distance(r, g, b, *key_rgb) <= tol * 0.55:
                    bg_mask[idx] = 1
                    hole_removed += 1

    # 3) 应用透明 mask 并强制清零 RGB
    bg_removed = 0
    for y in range(h):
        row = y * w
        for x in range(w):
            if bg_mask[row + x]:
                px[x, y] = (0, 0, 0, 0)
                bg_removed += 1

    # 4) 紧贴背景的 2px 边缘带：柔和去紫边（despill）+ 高洋红半透明边缘弱化
    despilled_count = 0
    edge_band = bytearray(w * h)
    for y in range(h):
        row = y * w
        for x in range(w):
            if bg_mask[row + x]:
                continue
            # 距透明背景 2px 内
            near = False
            for dy in (-2, -1, 0, 1, 2):
                ny = y + dy
                if ny < 0 or ny >= h:
                    near = True
                    break
                for dx in (-2, -1, 0, 1, 2):
                    nx = x + dx
                    if nx < 0 or nx >= w or bg_mask[ny * w + nx]:
                        near = True
                        break
                if near:
                    break
            if near:
                edge_band[row + x] = 1

    if despill and use_magenta:
        for y in range(h):
            row = y * w
            for x in range(w):
                if not edge_band[row + x]:
                    continue
                r, g, b, a = px[x, y]
                if a == 0:
                    continue
                sc = magenta_score(r, g, b)
                if sc >= edge_feather:
                    # 强洋红抗锯齿残留边直接剔除为透明
                    px[x, y] = (0, 0, 0, 0)
                    bg_mask[row + x] = 1
                    despilled_count += 1
                elif min(r, b) > g + 8:
                    # 检查是否仅 1px 贴边或明显偏紫：1px 强去溢色，2px 轻微去溢色
                    adj1 = False
                    for nx, ny in ((x - 1, y), (x + 1, y), (x, y - 1), (x, y + 1)):
                        if 0 <= nx < w and 0 <= ny < h and bg_mask[ny * w + nx]:
                            adj1 = True
                            break
                    # 防止压低白/浅粉高光：仅在偏紫显著或贴边时压制
                    strength = 0.92 if (adj1 and sc > 0.05) else (0.75 if adj1 else 0.45)
                    if adj1 and (r - g > 20 and b - g > 20) and (abs(r - b) < 90):
                        nr, ng, nb = despilled_pixel(r, g, b, strength)
                        na = a
                        if sc > 0.12:
                            denom = max(0.01, edge_feather - 0.12)
                            na = max(0, int(round(a * (1.0 - (sc - 0.12) / denom * 0.7))))
                        if na == 0:
                            px[x, y] = (0, 0, 0, 0)
                        else:
                            px[x, y] = (nr, ng, nb, na)
                        despilled_count += 1
                    elif sc > 0.08:
                        nr, ng, nb = despilled_pixel(r, g, b, strength)
                        px[x, y] = (nr, ng, nb, a)
                        despilled_count += 1

    # 5) 去孤立噪点
    specks_removed = remove_small_components(rgba, min_pixels=min_component, alpha_thresh=20)

    # 6) 最后强制兜底清零所有 alpha==0 像素的 RGB 并统计残留洋红像素
    cleared_rgb = clear_transparent_rgb(rgba)
    residual_magenta = 0
    if use_magenta:
        for y in range(h):
            for x in range(w):
                r, g, b, a = px[x, y]
                if a > 0 and magenta_score(r, g, b) >= 0.30:
                    residual_magenta += 1

    total = w * h
    report: Dict[str, object] = {
        "size": [w, h],
        "keyColor": list(key_rgb),
        "useMagentaMode": use_magenta,
        "bgRemovedPixels": bg_removed,
        "bgRemovedRatio": round(bg_removed / total, 4) if total else 0,
        "holeRemovedPixels": hole_removed,
        "despilledPixels": despilled_count,
        "specksRemovedPixels": specks_removed,
        "clearedTransparentRgb": cleared_rgb,
        "residualMagentaPixels": residual_magenta,
    }
    return rgba, report


def make_before_after_compare(raw_img: Image.Image, keyed_img: Image.Image) -> Image.Image:
    """生成抠图前后左右对比图（左：原稿，右：棋盘格+透明结果）。"""
    rw, rh = raw_img.size
    max_side = 768
    scale = min(1.0, max_side / max(rw, rh))
    nw, nh = max(1, int(round(rw * scale))), max(1, int(round(rh * scale)))

    left = raw_img.convert("RGBA").resize((nw, nh), Image.Resampling.LANCZOS)
    right_fg = keyed_img.convert("RGBA").resize((nw, nh), Image.Resampling.LANCZOS)
    right = make_checkerboard(nw, nh, tile=14)
    right.alpha_composite(right_fg)

    pad = 16
    bar_h = 34
    out = Image.new("RGBA", (nw * 2 + pad * 3, nh + bar_h + pad * 2), (24, 28, 36, 255))
    draw = ImageDraw.Draw(out)
    draw.text((pad, 10), "RAW (Chroma Key Input)", fill=(235, 240, 248, 255))
    draw.text((pad * 2 + nw, 10), "KEYED (True Alpha + Zero-RGB + Despill)", fill=(134, 239, 172, 255))
    out.alpha_composite(left, (pad, bar_h + pad))
    out.alpha_composite(right, (pad * 2 + nw, bar_h + pad))
    return out


def cmd_chroma_key(args: argparse.Namespace) -> None:
    inp = Path(args.input)
    out = Path(args.out)
    out.parent.mkdir(parents=True, exist_ok=True)
    raw = Image.open(inp).convert("RGBA")
    keyed, report = chroma_key_image(
        raw,
        key_color=args.key_color,
        tol=args.tol,
        hole_score=args.hole_score,
        despill=not args.no_despill,
        min_component=args.min_component,
        edge_feather=args.edge_feather,
    )
    keyed.save(out)
    report["output"] = out.as_posix()
    if args.compare_out:
        cmp_path = Path(args.compare_out)
        cmp_path.parent.mkdir(parents=True, exist_ok=True)
        cmp_img = make_before_after_compare(raw, keyed)
        cmp_img.save(cmp_path)
        report["compareOutput"] = cmp_path.as_posix()
    print(json.dumps(report, ensure_ascii=False, indent=2))


# ---------------------------------------------------------------------------
# 子命令 3: split-strip
# ---------------------------------------------------------------------------


def detect_column_spans(img: Image.Image, alpha_thresh: int = 20, min_gap: int = 6, min_width: int = 20) -> List[Tuple[int, int]]:
    """按垂直投影自动切分横排帧。"""
    rgba = img.convert("RGBA")
    w, h = rgba.size
    px = rgba.load()
    col_has = [False] * w
    for x in range(w):
        for y in range(h):
            if px[x, y][3] >= alpha_thresh:
                col_has[x] = True
                break
    # 合并极小缝隙（避免细小道具与主体分离）
    spans: List[Tuple[int, int]] = []
    start = None
    gap = 0
    for x, active in enumerate(col_has):
        if active:
            if start is None:
                start = x
            gap = 0
        else:
            if start is not None:
                gap += 1
                if gap >= min_gap:
                    end = x - gap + 1
                    if end - start >= min_width:
                        spans.append((start, end))
                    start = None
                    gap = 0
    if start is not None:
        end = w - gap
        if end - start >= min_width:
            spans.append((start, end))
    return spans


def cmd_split_strip(args: argparse.Namespace) -> None:
    inp = Path(args.input)
    out_dir = Path(args.out_dir)
    out_dir.mkdir(parents=True, exist_ok=True)
    img = Image.open(inp).convert("RGBA")
    w, h = img.size

    frames_meta = []
    if args.mode == "grid":
        cols, rows = args.cols, args.rows
        cw, ch = w / cols, h / rows
        idx = 0
        for r in range(rows):
            for c in range(cols):
                x0 = int(round(c * cw))
                y0 = int(round(r * ch))
                x1 = int(round((c + 1) * cw))
                y1 = int(round((r + 1) * ch))
                crop, _ = clean_rgba_image(img.crop((x0, y0, x1, y1)))
                bb = alpha_bbox(crop, 20)
                if bb is None:
                    continue
                if args.trim:
                    crop = crop.crop(bb)
                p = out_dir / f"frame-{idx:02d}.png"
                crop.save(p)
                frames_meta.append({"index": idx, "path": p.as_posix(), "box": [x0, y0, x1, y1], "size": list(crop.size)})
                idx += 1
    else:
        spans = detect_column_spans(img, min_gap=args.min_gap, min_width=args.min_width)
        if args.expected and len(spans) != args.expected:
            # 若自动投影数量与期望不一致，回退为等宽网格切分并在 JSON 中明确标记
            cw = w / args.expected
            spans = [(int(round(i * cw)), int(round((i + 1) * cw))) for i in range(args.expected)]
            method = "grid-fallback"
        else:
            method = "projection"
        for idx, (x0, x1) in enumerate(spans):
            crop, _ = clean_rgba_image(img.crop((x0, 0, x1, h)))
            bb = alpha_bbox(crop, 20)
            if bb and args.trim:
                crop = crop.crop(bb)
            p = out_dir / f"frame-{idx:02d}.png"
            crop.save(p)
            frames_meta.append({"index": idx, "path": p.as_posix(), "spanX": [x0, x1], "size": list(crop.size), "method": method})

    print(json.dumps({"input": inp.as_posix(), "count": len(frames_meta), "frames": frames_meta}, ensure_ascii=False, indent=2))


# ---------------------------------------------------------------------------
# 子命令 4: pack-row
# ---------------------------------------------------------------------------


def pack_frames_to_row(
    frame_paths: List[Path],
    frame_w: int = 192,
    frame_h: int = 208,
    cols: int = 8,
    target_height: Optional[int] = None,
    max_width_pad: int = 10,
    top_pad: int = 10,
    bottom_pad: int = 10,
    anchor: str = "bottom",
    mirror_horizontal: bool = False,
) -> Tuple[Image.Image, Dict[str, object]]:
    """
    将一轨多帧等比统一缩放后，放进 cols * frame_w × frame_h 的透明行条。
    使用统一缩放系数（优先保证同轨最大高度或指定 target_height 一致，避免帧间忽大忽小）。
    """
    cropped_frames: List[Image.Image] = []
    bboxes: List[Tuple[int, int]] = []
    for p in frame_paths:
        im, _ = clean_rgba_image(Image.open(p))
        if mirror_horizontal:
            im = im.transpose(Image.Transpose.FLIP_LEFT_RIGHT)
        bb = alpha_bbox(im, 20)
        if bb is None:
            raise ValueError(f"帧图像完全透明: {p}")
        sub = im.crop(bb)
        cropped_frames.append(sub)
        bboxes.append(sub.size)

    max_raw_h = max(sz[1] for sz in bboxes)
    max_raw_w = max(sz[0] for sz in bboxes)
    avail_h = frame_h - top_pad - bottom_pad
    avail_w = frame_w - max_width_pad * 2

    if target_height is not None and target_height > 0:
        scale_h = target_height / max_raw_h
        # 绝不允许超过安全框导致触边裁切
        scale = min(scale_h, avail_h / max_raw_h, avail_w / max_raw_w)
    else:
        scale = min(avail_h / max_raw_h, avail_w / max_raw_w)

    sheet_cols = max(cols, len(cropped_frames))
    row_img = Image.new("RGBA", (sheet_cols * frame_w, frame_h), (0, 0, 0, 0))
    cell_reports = []

    for i, sub in enumerate(cropped_frames):
        nw = max(1, int(round(sub.width * scale)))
        nh = max(1, int(round(sub.height * scale)))
        resized = sub.resize((nw, nh), Image.Resampling.LANCZOS)
        # 过滤 Lanczos 引入的极弱噪点 alpha 与重采样洋红微像素，清零 alpha==0 的 RGB
        rpx = resized.load()
        for yy in range(nh):
            for xx in range(nw):
                rr, gg, bb_c, aa = rpx[xx, yy]
                if aa < 8:
                    rpx[xx, yy] = (0, 0, 0, 0)
                elif magenta_score(rr, gg, bb_c) >= 0.25:
                    nr, ng, nb = despilled_pixel(rr, gg, bb_c, 0.95)
                    rpx[xx, yy] = (nr, ng, nb, aa)

        dx = i * frame_w + (frame_w - nw) // 2
        if anchor == "center":
            dy = (frame_h - nh) // 2
        elif anchor == "top":
            dy = top_pad
        else:
            dy = frame_h - bottom_pad - nh

        # 夹紧防止任何浮点舍入触边
        dy = max(0, min(frame_h - nh, dy))
        row_img.alpha_composite(resized, (dx, dy))

        local_x = dx - i * frame_w
        clipped = (local_x < 1 or dy < 1 or local_x + nw > frame_w - 1 or dy + nh > frame_h - 1)
        cell_reports.append({
            "col": i,
            "rawSize": [sub.width, sub.height],
            "packedSize": [nw, nh],
            "offset": [local_x, dy],
            "bottomMargin": frame_h - (dy + nh),
            "clippedEdge": clipped,
        })

    cleared = clear_transparent_rgb(row_img)
    return row_img, {
        "frameCount": len(cropped_frames),
        "cols": sheet_cols,
        "frameSize": [frame_w, frame_h],
        "uniformScale": round(scale, 4),
        "anchor": anchor,
        "bottomPad": bottom_pad,
        "clearedTransparentRgb": cleared,
        "cells": cell_reports,
    }


def cmd_pack_row(args: argparse.Namespace) -> None:
    paths = [Path(p) for p in args.frames]
    out = Path(args.out)
    out.parent.mkdir(parents=True, exist_ok=True)
    row_img, rep = pack_frames_to_row(
        paths,
        frame_w=args.frame_w,
        frame_h=args.frame_h,
        cols=args.cols,
        target_height=args.target_height,
        max_width_pad=args.pad_x,
        top_pad=args.pad_top,
        bottom_pad=args.pad_bottom,
        anchor=args.anchor,
        mirror_horizontal=args.mirror,
    )
    row_img.save(out)
    rep["output"] = out.as_posix()
    print(json.dumps(rep, ensure_ascii=False, indent=2))


# ---------------------------------------------------------------------------
# 子命令 5: assemble-sheet
# ---------------------------------------------------------------------------


def quantize_palette_rgba(img: Image.Image, colors: int) -> Image.Image:
    """对平涂赛璐璐图集做无抖动色板减色（保留 alpha==0 为全零），以显著提升无损精确 WebP 压缩率。"""
    if colors <= 0:
        return img
    # FASTOCTREE 是 Pillow 支持 RGBA 的无抖动量化算法
    q = img.convert("RGBA").quantize(
        colors=colors,
        method=Image.Quantize.FASTOCTREE,
        dither=Image.Dither.NONE,
    ).convert("RGBA")
    clear_transparent_rgb(q)
    return q


def cmd_assemble_sheet(args: argparse.Namespace) -> None:
    spec = json.loads(Path(args.spec).read_text(encoding="utf-8"))
    fw = int(spec["frameWidth"])
    fh = int(spec["frameHeight"])
    cols = int(spec["columns"])
    rows_def = spec["rows"]
    rows = len(rows_def)
    base_dir = Path(args.spec).parent

    sheet = Image.new("RGBA", (cols * fw, rows * fh), (0, 0, 0, 0))
    for r_idx, entry in enumerate(rows_def):
        row_path = Path(entry["path"])
        if not row_path.is_absolute():
            row_path = base_dir / row_path
        row_img, _ = clean_rgba_image(Image.open(row_path))
        if row_img.height != fh:
            raise SystemExit(f"行 {entry.get('name', r_idx)} 高度 {row_img.height} != 期望 {fh}")
        if row_img.width > cols * fw:
            raise SystemExit(f"行 {entry.get('name', r_idx)} 宽度 {row_img.width} > 图集宽度 {cols * fw}")
        sheet.alpha_composite(row_img, (0, r_idx * fh))

    cleared = clear_transparent_rgb(sheet)
    palette_colors = int(getattr(args, "palette_colors", 0) or 0)
    if palette_colors > 0:
        sheet = quantize_palette_rgba(sheet, palette_colors)
        cleared += clear_transparent_rgb(sheet)
    out = Path(args.out)
    out.parent.mkdir(parents=True, exist_ok=True)
    webp_lossless = None
    warning = None
    if out.suffix.lower() == ".webp":
        # 默认使用 lossless=True, exact=True 防止有损块编码在 alpha==0 区域重新引入非零 RGB；
        # 仅当显式传入 --lossy 时才允许有损压缩以权衡体积。
        webp_lossless = not args.lossy
        if webp_lossless:
            sheet.save(out, format="WEBP", lossless=True, exact=True, method=6)
        else:
            sheet.save(out, format="WEBP", quality=args.quality, method=6, exact=False)
            warning = "lossy WebP may reintroduce non-zero RGB under alpha==0 pixels"
    else:
        sheet.save(out)
    # 写盘后回读校验真实解码后的透明像素 RGB 残影
    decoded = Image.open(out).convert("RGBA")
    dpx = decoded.load()
    decoded_bad_rgb = 0
    for yy in range(decoded.height):
        for xx in range(decoded.width):
            rr, gg, bb_c, aa = dpx[xx, yy]
            if aa == 0 and (rr or gg or bb_c):
                decoded_bad_rgb += 1
    out_report: Dict[str, object] = {
        "output": out.as_posix(),
        "sheetSize": list(sheet.size),
        "frameSize": [fw, fh],
        "columns": cols,
        "rows": rows,
        "divisible": (sheet.width % fw == 0 and sheet.height % fh == 0),
        "paletteColors": palette_colors,
        "clearedTransparentRgb": cleared,
        "decodedBadTransparentRgb": decoded_bad_rgb,
    }
    if webp_lossless is not None:
        out_report["webpLossless"] = webp_lossless
    if warning:
        out_report["warning"] = warning
    print(json.dumps(out_report, ensure_ascii=False, indent=2))


# ---------------------------------------------------------------------------
# 子命令 6: contact-sheet
# ---------------------------------------------------------------------------


def build_contact_sheet(
    rows_spec: List[Dict[str, object]],
    frame_w: int,
    frame_h: int,
    cols: int,
    base_dir: Path,
    pad_bottom: int = 10,
    pad_side: int = 10,
    scale: float = 1.0,
) -> Tuple[Image.Image, Dict[str, object]]:
    """生成带棋盘格、红/青网格线、脚底基准线、行号与动作名标签的 Contact Sheet PNG。"""
    label_w = 220
    header_h = 34
    cw = max(1, int(round(frame_w * scale)))
    ch = max(1, int(round(frame_h * scale)))
    total_w = label_w + cols * cw
    total_h = header_h + len(rows_spec) * ch

    canvas = Image.new("RGBA", (total_w, total_h), (24, 28, 36, 255))
    draw = ImageDraw.Draw(canvas)
    try:
        font = ImageFont.truetype("arial.ttf", 14)
        font_sm = ImageFont.truetype("arial.ttf", 12)
    except Exception:
        font = ImageFont.load_default()
        font_sm = font

    # 顶栏列号
    draw.text((12, 9), f"Track ({frame_w}x{frame_h})", fill=(226, 232, 240, 255), font=font)
    for c in range(cols):
        tx = label_w + c * cw + cw // 2 - 4
        draw.text((tx, 10), str(c), fill=(148, 163, 184, 255), font=font_sm)

    qa_rows = []
    total_bad_rgb = 0
    total_clipped = 0
    total_residual_magenta = 0

    for r_idx, entry in enumerate(rows_spec):
        name = str(entry["name"])
        frames_count = int(entry.get("frames", cols))
        note = str(entry.get("note", ""))
        row_path = Path(str(entry["path"]))
        if not row_path.is_absolute():
            row_path = base_dir / row_path
        src_row = Image.open(row_path).convert("RGBA")
        src_y = int(entry.get("srcRow", 0)) * frame_h

        ry = header_h + r_idx * ch
        # 行标签区
        draw.rectangle([0, ry, label_w - 1, ry + ch - 1], fill=(30, 35, 46, 255))
        draw.line([(0, ry + ch - 1), (total_w, ry + ch - 1)], fill=(71, 85, 105, 255), width=1)
        draw.text((12, ry + 16), f"R{r_idx}  {name}", fill=(248, 250, 252, 255), font=font)
        draw.text((12, ry + 38), f"{frames_count} frames", fill=(148, 163, 184, 255), font=font_sm)
        if note:
            draw.text((12, ry + 58), note, fill=(251, 191, 36, 255), font=font_sm)

        row_cells = []
        for c in range(cols):
            cx = label_w + c * cw
            # 棋盘格单元底图
            checker = make_checkerboard(cw, ch, tile=10)
            canvas.alpha_composite(checker, (cx, ry))

            # 若存在该列帧则合成并检查像素
            if (c + 1) * frame_w <= src_row.width and src_y + frame_h <= src_row.height:
                cell = src_row.crop((c * frame_w, src_y, (c + 1) * frame_w, src_y + frame_h))
                px = cell.load()
                bad_rgb = 0
                non_empty = 0
                res_mag = 0
                for yy in range(frame_h):
                    for xx in range(frame_w):
                        rr, gg, bb_c, aa = px[xx, yy]
                        if aa == 0 and (rr or gg or bb_c):
                            bad_rgb += 1
                        if aa >= 16:
                            non_empty += 1
                        if aa > 0 and magenta_score(rr, gg, bb_c) >= 0.30:
                            res_mag += 1
                # 对所有槽位（含空白/全透明槽位）统一计入未清零透明 RGB 像素
                total_bad_rgb += bad_rgb
                if c < frames_count and non_empty > 0:
                    bb = alpha_bbox(cell, 16)
                    clipped = False
                    if bb:
                        if bb[0] == 0 or bb[1] == 0 or bb[2] == frame_w or bb[3] == frame_h:
                            clipped = True
                            total_clipped += 1
                    total_residual_magenta += res_mag
                    scaled_cell = cell.resize((cw, ch), Image.Resampling.LANCZOS) if scale != 1.0 else cell
                    canvas.alpha_composite(scaled_cell, (cx, ry))
                    row_cells.append({
                        "col": c,
                        "nonEmptyPixels": non_empty,
                        "bbox": list(bb) if bb else None,
                        "height": (bb[3] - bb[1]) if bb else 0,
                        "bottomPad": (frame_h - bb[3]) if bb else None,
                        "clippedBorder": clipped,
                        "badTransparentRgb": bad_rgb,
                        "residualMagentaPixels": res_mag,
                    })

            # 红格边界 + 青色安全框 + 绿色脚底基准线
            sx0 = cx + int(round(pad_side * scale))
            sy0 = ry + int(round(pad_bottom * scale))
            sx1 = cx + cw - int(round(pad_side * scale))
            sy1 = ry + ch - int(round(pad_bottom * scale))
            draw.rectangle([sx0, sy0, sx1, sy1], outline=(6, 182, 212, 110), width=1)
            base_y = ry + ch - int(round(pad_bottom * scale))
            draw.line([(cx, base_y), (cx + cw, base_y)], fill=(34, 197, 94, 190), width=1)
            mid_x = cx + cw // 2
            draw.line([(mid_x, ry), (mid_x, ry + ch)], fill=(6, 182, 212, 65), width=1)
            draw.rectangle([cx, ry, cx + cw - 1, ry + ch - 1], outline=(239, 68, 68, 175), width=1)

        qa_rows.append({"name": name, "frames": frames_count, "cells": row_cells})

    report = {
        "frameSize": [frame_w, frame_h],
        "columns": cols,
        "rowCount": len(rows_spec),
        "totalBadTransparentRgb": total_bad_rgb,
        "totalClippedBorder": total_clipped,
        "totalResidualMagenta": total_residual_magenta,
        "rows": qa_rows,
    }
    return canvas, report


def cmd_contact_sheet(args: argparse.Namespace) -> None:
    spec_path = Path(args.spec)
    spec = json.loads(spec_path.read_text(encoding="utf-8"))
    img, report = build_contact_sheet(
        rows_spec=spec["rows"],
        frame_w=int(spec.get("frameWidth", 192)),
        frame_h=int(spec.get("frameHeight", 208)),
        cols=int(spec.get("columns", 8)),
        base_dir=spec_path.parent,
        pad_bottom=int(spec.get("padBottom", 10)),
        pad_side=int(spec.get("padSide", 10)),
        scale=float(spec.get("scale", 1.0)),
    )
    out = Path(args.out)
    out.parent.mkdir(parents=True, exist_ok=True)
    img.save(out)
    report["output"] = out.as_posix()
    if args.report_out:
        rp = Path(args.report_out)
        rp.parent.mkdir(parents=True, exist_ok=True)
        rp.write_text(json.dumps(report, ensure_ascii=False, indent=2), encoding="utf-8")
    print(json.dumps(report, ensure_ascii=False, indent=2))


# ---------------------------------------------------------------------------
# CLI 入口
# ---------------------------------------------------------------------------


def build_parser() -> argparse.ArgumentParser:
    p = argparse.ArgumentParser(description="TinyLab .codex-pet 确定性图像处理流水线")
    sub = p.add_subparsers(dest="cmd", required=True)

    p_ref = sub.add_parser("extract-ref", help="从原始 spritesheet 提取参考帧与身高统计")
    p_ref.add_argument("--input", required=True)
    p_ref.add_argument("--out-dir", required=True)
    p_ref.add_argument("--frame-w", type=int, default=192)
    p_ref.add_argument("--frame-h", type=int, default=208)
    p_ref.set_defaults(func=cmd_extract_ref)

    p_ck = sub.add_parser("chroma-key", help="对纯色背景执行洪泛色键抠图与 RGB 清零")
    p_ck.add_argument("--input", required=True)
    p_ck.add_argument("--out", required=True)
    p_ck.add_argument("--compare-out", default="")
    p_ck.add_argument("--key-color", default="auto")
    p_ck.add_argument("--tol", type=float, default=115.0)
    p_ck.add_argument("--hole-score", type=float, default=0.30)
    p_ck.add_argument("--edge-feather", type=float, default=0.30)
    p_ck.add_argument("--min-component", type=int, default=24)
    p_ck.add_argument("--no-despill", action="store_true")
    p_ck.set_defaults(func=cmd_chroma_key)

    p_sp = sub.add_parser("split-strip", help="切分横排/网格原稿为单帧 PNG")
    p_sp.add_argument("--input", required=True)
    p_sp.add_argument("--out-dir", required=True)
    p_sp.add_argument("--mode", choices=["projection", "grid"], default="projection")
    p_sp.add_argument("--cols", type=int, default=4)
    p_sp.add_argument("--rows", type=int, default=1)
    p_sp.add_argument("--expected", type=int, default=0)
    p_sp.add_argument("--min-gap", type=int, default=6)
    p_sp.add_argument("--min-width", type=int, default=20)
    p_sp.add_argument("--trim", action="store_true")
    p_sp.set_defaults(func=cmd_split_strip)

    p_pk = sub.add_parser("pack-row", help="将单帧序列打包为标准行条 PNG")
    p_pk.add_argument("--frames", nargs="+", required=True)
    p_pk.add_argument("--out", required=True)
    p_pk.add_argument("--frame-w", type=int, default=192)
    p_pk.add_argument("--frame-h", type=int, default=208)
    p_pk.add_argument("--cols", type=int, default=8)
    p_pk.add_argument("--target-height", type=int, default=None)
    p_pk.add_argument("--pad-x", type=int, default=10)
    p_pk.add_argument("--pad-top", type=int, default=10)
    p_pk.add_argument("--pad-bottom", type=int, default=10)
    p_pk.add_argument("--anchor", choices=["bottom", "center", "top"], default="bottom")
    p_pk.add_argument("--mirror", action="store_true")
    p_pk.set_defaults(func=cmd_pack_row)

    p_as = sub.add_parser("assemble-sheet", help="将多行 PNG 拼装为整除网格图集")
    p_as.add_argument("--spec", required=True)
    p_as.add_argument("--out", required=True)
    p_as.add_argument("--quality", type=int, default=90)
    p_as.add_argument("--palette-colors", type=int, default=0, help="可选无抖动 RGBA 色板减色数（如 256，0=关闭；平涂画风显著减小无损精确 WebP 体积）")
    p_as.add_argument("--lossy", action="store_true", help="显式启用有损 WebP 压缩（默认 lossless+exact 保真零 RGB 残影）")
    p_as.set_defaults(func=cmd_assemble_sheet)

    p_cs = sub.add_parser("contact-sheet", help="生成带棋盘格与网格基准线的 QA Contact Sheet")
    p_cs.add_argument("--spec", required=True)
    p_cs.add_argument("--out", required=True)
    p_cs.add_argument("--report-out", default="")
    p_cs.set_defaults(func=cmd_contact_sheet)

    return p


def main() -> None:
    parser = build_parser()
    args = parser.parse_args()
    args.func(args)


if __name__ == "__main__":
    main()
