#!/usr/bin/env python3
"""人声分离引擎（MDX-Net / MelBand RoFormer，ONNX Runtime）。

支持模型（按文件名或 ONNX 元数据识别架构）：
- MDX-Net 系：Kim_Vocal_2 / UVR_MDXNET_KARA_2 / UVR-MDX-NET-Voc_FT，
  各模型 n_fft/dim_f/补偿系数按 UVR model_data 分别适配；管线与 UVR 一致：
  44.1kHz 立体声，Hann 窗居中 STFT，输入频谱最低 3 个 bin 置零，
  伴奏 = 原曲 - 人声×补偿系数。
- RoFormer 系：melband_roformer_kim_fp32（MelBand RoFormer），STFT 参数
  从 ONNX 元数据读取（n_fft=2048、hop=441、分块 352800 样点），
  模型输出人声频谱，伴奏 = 原曲 - 人声。

两种调用模式：
1) 媒体模式（--format wav|flac|mp3）：--input 是音频或 mp4 等视频文件，
   用 FFmpeg 抽音频（44.1kHz 立体声）并把结果编码到 --vocals/--inst。
2) 裸流模式（兼容旧调用）：--input 是 44.1kHz 立体声 float32le 裸流，
   --vocals/--inst 输出同格式裸流，编解码由宿主完成。

选项：--segment 128/256/512（MDX 映射 dim_t；RoFormer 图分块固定，
映射为重叠密度）、--overlap default/0.25/0.5/0.75、
--only both|vocals|instrumental、--sample30 只处理前 30 秒、
--wav-bitdepth pcm16|pcm24|pcm32|float、--normalize/--no-normalize
输出标准化防爆音、--device gpu|cpu|auto（DirectML 失败回退 CPU）。

stdout 日志行：MODEL / DEVICE / FALLBACK / PROGRESS done total /
PEAK name value / GAIN value / DONE 秒数 / ERROR 信息。
仅依赖标准库 + NumPy + ONNX Runtime（嵌入式 Python 环境）。
"""
import argparse
import os
import shutil
import subprocess
import sys
import time

import numpy as np
import onnxruntime as ort

SR = 44100

# 子进程（ffmpeg）隐藏黑色控制台窗口：本脚本被主程序以 CREATE_NO_WINDOW
# 启动、自身无控制台，ffmpeg 若不带此标志会自己弹出一个黑窗。
NO_WINDOW = getattr(subprocess, "CREATE_NO_WINDOW", 0)

# MDX-Net 已知模型参数（UVR model_data）：n_fft / dim_f / dim_t / 补偿系数
# primary: 模型直接预测的那一轨。Karaoke 2 预测的是"除主唱外的一切"
# （伴奏+和声），主唱人声 = 原曲 - 预测×补偿系数。
MDX_MODELS = {
    "kim_vocal_2.onnx": dict(n_fft=7680, dim_f=3072, dim_t=256, compensate=1.009,
                             primary="vocals"),
    "uvr_mdxnet_kara_2.onnx": dict(n_fft=5120, dim_f=2048, dim_t=256, compensate=1.065,
                                   primary="instrumental"),
    "uvr-mdx-net-voc_ft.onnx": dict(n_fft=7680, dim_f=3072, dim_t=256, compensate=1.021,
                                    primary="vocals"),
}
MDX_HOP = 1024

# 兼容旧模块级常量（Voc_FT 参数）与旧测试
N_FFT = 7680
HOP = MDX_HOP
DIM_F = 3072
DIM_T = 256
COMPENSATE = 1.021
CHUNK = HOP * (DIM_T - 1)
TRIM = N_FFT // 2
GEN = CHUNK - 2 * TRIM
N_BINS = N_FFT // 2 + 1


def _hann(n):
    """周期 Hann 窗（与 torch.hann_window(periodic=True) 一致）。"""
    return (0.5 - 0.5 * np.cos(2.0 * np.pi * np.arange(n) / n)).astype(np.float32)


WINDOW = _hann(N_FFT)


# ---------------------------------------------------------------- MDX STFT

def mdx_stft(chunk, n_fft, dim_f, dim_t, zero_low_bins=True):
    """chunk: (2, hop*(dim_t-1)) -> 模型输入 (1, 4, dim_f, dim_t)。"""
    trim = n_fft // 2
    win = _hann(n_fft)
    padded = np.pad(chunk, ((0, 0), (trim, trim)), mode="reflect")
    frames = np.lib.stride_tricks.as_strided(
        padded,
        shape=(2, dim_t, n_fft),
        strides=(padded.strides[0], MDX_HOP * padded.strides[1], padded.strides[1]),
    )
    spec = np.fft.rfft(frames * win, n=n_fft, axis=2)[:, :, :dim_f]
    if zero_low_bins:
        spec[:, :, :3] = 0  # UVR 管线：最低 3 个 bin 置零
    out = np.empty((1, 4, dim_f, dim_t), dtype=np.float32)
    out[0, 0] = spec[0].real.T
    out[0, 1] = spec[0].imag.T
    out[0, 2] = spec[1].real.T
    out[0, 3] = spec[1].imag.T
    return out


def mdx_istft(spec4, n_fft, dim_f, dim_t):
    """spec4: (1, 4, dim_f, dim_t) -> (2, hop*(dim_t-1))。"""
    trim = n_fft // 2
    win = _hann(n_fft)
    n_bins = n_fft // 2 + 1
    full = np.zeros((2, dim_t, n_bins), dtype=np.complex64)
    full[0, :, :dim_f] = (spec4[0, 0] + 1j * spec4[0, 1]).T
    full[1, :, :dim_f] = (spec4[0, 2] + 1j * spec4[0, 3]).T
    frames = np.fft.irfft(full, n=n_fft, axis=2).astype(np.float32) * win
    chunk = MDX_HOP * (dim_t - 1)
    total = chunk + 2 * trim
    out = np.zeros((2, total), dtype=np.float32)
    env = np.zeros(total, dtype=np.float32)
    win_sq = win * win
    for i in range(dim_t):
        s = i * MDX_HOP
        out[:, s:s + n_fft] += frames[:, i]
        env[s:s + n_fft] += win_sq
    nz = env > 1e-8
    out[:, nz] /= env[nz]
    return out[:, trim:trim + chunk]


def stft(chunk):
    """兼容旧接口：Voc_FT 参数（不置零低频 bin，保持 STFT/ISTFT 往返恒等；
    分离管线内部走 mdx_stft 并按 UVR 置零最低 3 个 bin）。"""
    return mdx_stft(chunk, N_FFT, DIM_F, DIM_T, zero_low_bins=False)


def istft(spec4):
    """兼容旧接口：Voc_FT 参数。"""
    return mdx_istft(spec4, N_FFT, DIM_F, DIM_T)


# ------------------------------------------------- ONNX 声明形状改写（纯标准库）
# MDX 图的算子支持任意 dim_t，但输入/输出声明形状钉死 256，ORT 会拒绝
# 其他尺寸。segment != 256 时在内存里把声明的 dim_t 改成目标值：
# 解析 protobuf wire format，只动 graph.input/output 的第 4 维 dim_value，
# 并去掉 value_info（形状提示，留着会与新尺寸矛盾）。

def _read_varint(buf, pos):
    result = shift = 0
    while True:
        b = buf[pos]
        pos += 1
        result |= (b & 0x7F) << shift
        if not b & 0x80:
            return result, pos
        shift += 7


def _write_varint(value):
    out = bytearray()
    while True:
        b = value & 0x7F
        value >>= 7
        if value:
            out.append(b | 0x80)
        else:
            out.append(b)
            return bytes(out)


def _parse_fields(buf):
    """返回 [(field_no, wire_type, raw_value_bytes_or_int)]，raw 含 tag 之后部分。"""
    fields = []
    pos = 0
    while pos < len(buf):
        tag, pos = _read_varint(buf, pos)
        field_no, wire = tag >> 3, tag & 7
        if wire == 0:
            value, pos = _read_varint(buf, pos)
            fields.append((field_no, wire, value))
        elif wire == 2:
            length, pos = _read_varint(buf, pos)
            fields.append((field_no, wire, buf[pos:pos + length]))
            pos += length
        elif wire == 5:
            fields.append((field_no, wire, buf[pos:pos + 4]))
            pos += 4
        elif wire == 1:
            fields.append((field_no, wire, buf[pos:pos + 8]))
            pos += 8
        else:
            raise ValueError(f"不支持的 protobuf wire type {wire}")
    return fields


def _build_fields(fields):
    out = bytearray()
    for field_no, wire, value in fields:
        out += _write_varint((field_no << 3) | wire)
        if wire == 0:
            out += _write_varint(value)
        elif wire == 2:
            out += _write_varint(len(value))
            out += value
        else:
            out += value
    return bytes(out)


def _patch_value_info(buf, old_dim_t, new_dim_t):
    """ValueInfoProto: field2=type; TypeProto field1=tensor_type;
    Tensor field2=shape; Shape field1=dim(repeated); Dimension field1=dim_value。"""
    fields = _parse_fields(buf)
    out = []
    for field_no, wire, value in fields:
        if field_no == 2 and wire == 2:
            type_fields = []
            for tf, tw, tv in _parse_fields(value):
                if tf == 1 and tw == 2:
                    tensor_fields = []
                    for xf, xw, xv in _parse_fields(tv):
                        if xf == 2 and xw == 2:
                            dims = _parse_fields(xv)
                            new_dims = []
                            for idx, (df, dw, dv) in enumerate(dims):
                                if idx == 3 and df == 1 and dw == 2:
                                    dim_fields = [
                                        (f, w, (new_dim_t if (f == 1 and w == 0 and v == old_dim_t) else v))
                                        for f, w, v in _parse_fields(dv)
                                    ]
                                    dv = _build_fields(dim_fields)
                                new_dims.append((df, dw, dv))
                            xv = _build_fields(new_dims)
                        tensor_fields.append((xf, xw, xv))
                    tv = _build_fields(tensor_fields)
                type_fields.append((tf, tw, tv))
            value = _build_fields(type_fields)
        out.append((field_no, wire, value))
    return _build_fields(out)


def patch_mdx_dim_t(model_bytes, old_dim_t, new_dim_t):
    """把 MDX 模型声明的 dim_t 改为 new_dim_t，返回新模型字节。"""
    fields = _parse_fields(model_bytes)
    out = []
    for field_no, wire, value in fields:
        if field_no == 7 and wire == 2:  # ModelProto.graph
            graph = _parse_fields(value)
            # initializer 名字集合：graph.input 里混有权重声明，不能误改
            init_names = set()
            for gf, gw, gv in graph:
                if gf == 5 and gw == 2:  # graph.initializer (TensorProto)
                    for tf, tw, tv in _parse_fields(gv):
                        if tf == 1 and tw == 2:
                            init_names.add(tv)
            graph_fields = []
            for gf, gw, gv in graph:
                if gf == 13:
                    continue  # 去掉 value_info 形状提示
                if gf in (11, 12) and gw == 2:  # graph.input / output
                    name = None
                    for vf, vw, vv in _parse_fields(gv):
                        if vf == 1 and vw == 2:
                            name = vv
                    if name not in init_names:
                        gv = _patch_value_info(gv, old_dim_t, new_dim_t)
                graph_fields.append((gf, gw, gv))
            value = _build_fields(graph_fields)
        out.append((field_no, wire, value))
    return _build_fields(out)


# ------------------------------------------------------------------ 分块引擎

def _overlap_add(mix, chunk_len, gen_len, step, window, process_chunk, progress):
    """通用重叠相加：process_chunk(输入块 (2,chunk_len)) -> 中间 gen_len 样点。

    输入块相对输出位置左移 (chunk_len-gen_len)//2（MDX 的 trim；RoFormer
    chunk_len==gen_len 时为 0）。window 为 gen_len 长权重，包络归一化。
    """
    n = mix.shape[1]
    shift = (chunk_len - gen_len) // 2
    # 输出坐标两侧各留 pad_out，使首尾样点落在窗的内部而非边缘
    pad_out = max(0, gen_len - step)
    pad_in = pad_out + shift
    padded = np.zeros((2, n + 2 * pad_in), dtype=np.float32)
    padded[:, pad_in:pad_in + n] = mix
    total_out = n + 2 * pad_out  # 真实信号位于 [pad_out, pad_out+n)
    starts = list(range(0, total_out - gen_len + 1, step)) or [0]
    if total_out - gen_len > starts[-1]:
        starts.append(total_out - gen_len)
    acc = np.zeros((2, total_out), dtype=np.float32)
    env = np.zeros(total_out, dtype=np.float32)
    for i, s in enumerate(starts):
        # 输出位置 s 对应 padded 输入块起点恰为 s（pad_in 设计如此）
        chunk = padded[:, s:s + chunk_len]
        if chunk.shape[1] < chunk_len:
            chunk = np.pad(chunk, ((0, 0), (0, chunk_len - chunk.shape[1])))
        wave = process_chunk(chunk)
        acc[:, s:s + gen_len] += wave * window
        env[s:s + gen_len] += window
        progress(i + 1, len(starts))
    nz = env > 1e-6
    acc[:, nz] /= env[nz]
    return acc[:, pad_out:pad_out + n]


def separate_mdx(sess, mix, params, segment, overlap, progress):
    n_fft, dim_f = params["n_fft"], params["dim_f"]
    dim_t = segment
    chunk_len = MDX_HOP * (dim_t - 1)
    gen_len = chunk_len - n_fft  # chunk - 2*trim
    step = max(1, int(round(gen_len * (1.0 - overlap))))
    window = np.ones(gen_len, dtype=np.float32) if overlap <= 0 else _hann(gen_len)
    in_name = sess.get_inputs()[0].name

    def process(chunk):
        spec = sess.run(None, {in_name: mdx_stft(chunk, n_fft, dim_f, dim_t)})[0]
        wave = mdx_istft(spec, n_fft, dim_f, dim_t)
        trim = n_fft // 2
        return wave[:, trim:trim + gen_len]

    pred = _overlap_add(mix, chunk_len, gen_len, step, window, process, progress)
    pred = pred * np.float32(params["compensate"])
    if params.get("primary") == "instrumental":
        return mix - pred  # 预测的是伴奏侧，人声为残差
    return pred


class RoFormerParams:
    def __init__(self, meta, input_shape):
        self.n_fft = int(meta.get("stft_n_fft", 2048))
        self.hop = int(meta.get("stft_hop_length", 441))
        self.win = int(meta.get("stft_win_length", self.n_fft))
        self.chunk = int(meta.get("segment_samples", 352800))
        # input_shape: [1, 2, n_fft/2+1, T]
        self.frames = int(input_shape[3]) if len(input_shape) == 4 else self.chunk // self.hop + 1
        self.window = _hann(self.win)


def _roformer_stft(chunk, p):
    """chunk (2, chunk_samples) -> (real, imag) 各 (1, 2, n_bins, T)。"""
    trim = p.n_fft // 2
    padded = np.pad(chunk, ((0, 0), (trim, trim)), mode="reflect")
    frames = np.lib.stride_tricks.as_strided(
        padded,
        shape=(2, p.frames, p.n_fft),
        strides=(padded.strides[0], p.hop * padded.strides[1], padded.strides[1]),
    )
    spec = np.fft.rfft(frames * p.window, n=p.n_fft, axis=2)  # (2, T, bins)
    real = np.ascontiguousarray(spec.real.transpose(0, 2, 1)[None], dtype=np.float32)
    imag = np.ascontiguousarray(spec.imag.transpose(0, 2, 1)[None], dtype=np.float32)
    return real, imag


def _roformer_istft(real, imag, p):
    """real/imag (2, n_bins, T) -> (2, chunk_samples)。"""
    trim = p.n_fft // 2
    spec = (real + 1j * imag).transpose(0, 2, 1)  # (2, T, bins)
    frames = np.fft.irfft(spec, n=p.n_fft, axis=2).astype(np.float32) * p.window
    total = p.hop * (p.frames - 1) + p.n_fft
    out = np.zeros((2, total), dtype=np.float32)
    env = np.zeros(total, dtype=np.float32)
    win_sq = p.window * p.window
    for i in range(p.frames):
        s = i * p.hop
        out[:, s:s + p.n_fft] += frames[:, i]
        env[s:s + p.n_fft] += win_sq
    nz = env > 1e-8
    out[:, nz] /= env[nz]
    return out[:, trim:trim + p.chunk]


def separate_roformer(sess, mix, params, segment, overlap, progress):
    # 图分块长度固定；segment 映射重叠密度：128 步进×2，256 原生，512 步进÷2
    base_overlap = 0.75 if overlap is None else overlap
    step = params.chunk * (1.0 - base_overlap)
    if segment == 128:
        step *= 2
    elif segment == 512:
        step /= 2
    step = int(min(max(round(step), params.chunk // 16), params.chunk))
    window = _hann(params.chunk)
    in_names = [i.name for i in sess.get_inputs()]

    def process(chunk):
        real, imag = _roformer_stft(chunk, params)
        feed = {in_names[0]: real, in_names[1]: imag}
        out_real, out_imag = sess.run(None, feed)[:2]
        # 输出 (1, 1, 2, bins, T)：第 0 个 stem = 人声
        return _roformer_istft(out_real[0, 0], out_imag[0, 0], params)

    return _overlap_add(mix, params.chunk, params.chunk, step, window, process, progress)


# ------------------------------------------------------------------ FFmpeg

MEDIA_EXTS = {
    ".mp3", ".flac", ".wav", ".m4a", ".ogg", ".aac", ".wma", ".opus",
    ".mp4", ".mkv", ".mov", ".webm", ".avi", ".flv", ".wmv", ".m4v",
    ".ts", ".mpg", ".mpeg", ".3gp", ".aif", ".aiff",
}


def find_ffmpeg(explicit):
    if explicit:
        return explicit
    here = os.path.dirname(os.path.abspath(__file__))
    names = ("ffmpeg.exe", "ffmpeg") if os.name == "nt" else ("ffmpeg",)
    for name in names:
        cand = os.path.join(here, name)
        if os.path.isfile(cand):
            return cand
    return shutil.which("ffmpeg") or "ffmpeg"


def decode_media(ffmpeg, path, sample30):
    cmd = [ffmpeg, "-v", "error", "-y", "-i", path]
    if sample30:
        cmd += ["-t", "30"]
    cmd += ["-vn", "-ar", str(SR), "-ac", "2", "-f", "f32le", "pipe:1"]
    proc = subprocess.run(cmd, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                          creationflags=NO_WINDOW)
    if proc.returncode != 0:
        tail = proc.stderr.decode("utf-8", "replace").strip().splitlines()
        raise RuntimeError("音频解码失败：" + (tail[-1] if tail else path))
    raw = np.frombuffer(proc.stdout, dtype=np.float32)
    if raw.size % 2:
        raw = raw[:-1]
    return raw.reshape(-1, 2).T.copy()


def encode_media(ffmpeg, stem, path, fmt, bitdepth):
    folder = os.path.dirname(os.path.abspath(path))
    os.makedirs(folder, exist_ok=True)
    cmd = [ffmpeg, "-v", "error", "-y", "-f", "f32le", "-ar", str(SR), "-ac", "2",
           "-i", "pipe:0"]
    if fmt == "wav":
        codec = {"pcm16": "pcm_s16le", "pcm24": "pcm_s24le",
                 "pcm32": "pcm_s32le", "float": "pcm_f32le"}[bitdepth]
        cmd += ["-codec:a", codec]
    elif fmt == "flac":
        cmd += ["-codec:a", "flac"]
        if bitdepth in ("pcm24", "pcm32", "float"):
            cmd += ["-sample_fmt", "s32", "-bits_per_raw_sample", "24"]
        else:
            cmd += ["-sample_fmt", "s16"]
    elif fmt == "mp3":
        cmd += ["-codec:a", "libmp3lame", "-b:a", "320k"]
    cmd.append(path)
    proc = subprocess.run(cmd, input=stem.T.astype(np.float32).tobytes(),
                          stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                          creationflags=NO_WINDOW)
    if proc.returncode != 0:
        tail = proc.stderr.decode("utf-8", "replace").strip().splitlines()
        raise RuntimeError("输出编码失败：" + (tail[-1] if tail else path))


# ------------------------------------------------------------------ 主流程

def make_session(model_source, use_gpu, threads):
    so = ort.SessionOptions()
    so.intra_op_num_threads = threads or (os.cpu_count() or 4)
    size = len(model_source) if isinstance(model_source, (bytes, bytearray)) \
        else os.path.getsize(model_source)
    if use_gpu:
        so.graph_optimization_level = ort.GraphOptimizationLevel.ORT_ENABLE_ALL
        so.enable_mem_pattern = False  # DirectML 推荐关闭内存模式
    elif size > 200 * 1024 * 1024:
        # 大模型（RoFormer 约 0.95GB）CPU 推理：关 arena/内存模式并降图优化，
        # 否则常数折叠与 arena 扩张会把内存峰值推到 5GB+（实测 OOM）
        so.graph_optimization_level = ort.GraphOptimizationLevel.ORT_ENABLE_BASIC
        so.enable_cpu_mem_arena = False
        so.enable_mem_pattern = False
    else:
        so.graph_optimization_level = ort.GraphOptimizationLevel.ORT_ENABLE_ALL
    providers = ["DmlExecutionProvider", "CPUExecutionProvider"] if use_gpu \
        else ["CPUExecutionProvider"]
    return ort.InferenceSession(model_source, so, providers=providers)


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--model", required=True)
    ap.add_argument("--input", required=True)
    ap.add_argument("--vocals")
    ap.add_argument("--inst")
    ap.add_argument("--threads", type=int, default=0)
    ap.add_argument("--device", choices=["auto", "gpu", "cpu"], default="auto",
                    help="auto/gpu 优先 DirectML GPU，失败自动回退 CPU 并明说")
    ap.add_argument("--segment", type=int, default=256, choices=[0, 128, 256, 512])
    ap.add_argument("--overlap", default="default",
                    help="default/0.25/0.5/0.75（MDX 默认 0.25，RoFormer 默认 0.75）")
    ap.add_argument("--only", choices=["both", "vocals", "instrumental"], default="both")
    ap.add_argument("--sample30", action="store_true", help="只处理前 30 秒")
    ap.add_argument("--format", choices=["wav", "flac", "mp3"], default=None,
                    help="媒体模式输出格式；不传且输入非媒体文件时为裸流模式")
    ap.add_argument("--wav-bitdepth", choices=["pcm16", "pcm24", "pcm32", "float"],
                    default="pcm16")
    ap.add_argument("--normalize", dest="normalize", action="store_true", default=None,
                    help="输出峰值标准化到 0.99 防爆音")
    ap.add_argument("--no-normalize", dest="normalize", action="store_false")
    ap.add_argument("--ffmpeg", default=None, help="ffmpeg 路径，默认脚本同目录")
    args = ap.parse_args()

    segment = args.segment or 256
    if args.overlap == "default":
        overlap = None
    else:
        try:
            overlap = float(args.overlap)
        except ValueError:
            print(f"ERROR --overlap 取值无效：{args.overlap}", flush=True)
            return 2
        if not 0.0 <= overlap < 1.0:
            print(f"ERROR --overlap 必须在 [0,1)：{args.overlap}", flush=True)
            return 2

    ext = os.path.splitext(args.input)[1].lower()
    media_mode = args.format is not None or ext in MEDIA_EXTS
    fmt = args.format or "wav"
    ffmpeg = find_ffmpeg(args.ffmpeg) if media_mode else None

    # 读入混合音频 (2, N) float32
    try:
        if media_mode:
            mix = decode_media(ffmpeg, args.input, args.sample30)
        else:
            raw = np.fromfile(args.input, dtype=np.float32)
            if raw.size % 2:
                raw = raw[:-1]
            mix = raw.reshape(-1, 2).T.copy()
            if args.sample30:
                mix = mix[:, :30 * SR]
    except Exception as e:
        print(f"ERROR {e}", flush=True)
        return 2
    if mix.shape[1] == 0:
        print("ERROR 输入音频为空（无音轨或文件损坏）", flush=True)
        return 2

    # 识别架构与参数
    base = os.path.basename(args.model).lower()
    mdx_params = MDX_MODELS.get(base)
    model_source = args.model
    if mdx_params is not None:
        arch = "mdx"
        if segment != mdx_params["dim_t"]:
            with open(args.model, "rb") as f:
                model_source = patch_mdx_dim_t(f.read(), mdx_params["dim_t"], segment)
    elif "roformer" in base:
        arch = "roformer"
    else:
        arch = None  # 未知模型：建会话后按输入签名判定

    def run_all(use_gpu):
        sess = make_session(model_source, use_gpu, args.threads)
        active = sess.get_providers()
        label = "GPU(DirectML)" if "DmlExecutionProvider" in active else "CPU"
        print(f"DEVICE {label}", flush=True)
        meta = sess.get_modelmeta().custom_metadata_map or {}
        inputs = sess.get_inputs()
        is_roformer = arch == "roformer" or (
            arch is None and ("roformer" in meta.get("architecture", "")
                              or "roformer" in meta.get("model_family", "")
                              or inputs[0].name == "spec_real"))
        progress = lambda d, t: print(f"PROGRESS {d} {t}", flush=True)
        if is_roformer:
            params = RoFormerParams(meta, inputs[0].shape)
            print(f"MODEL {os.path.basename(args.model)} roformer "
                  f"chunk={params.chunk} segment={segment} "
                  f"overlap={'default' if overlap is None else overlap}", flush=True)
            return separate_roformer(sess, mix, params, segment, overlap, progress)
        params = mdx_params
        if params is None:
            dim_f = int(inputs[0].shape[2])
            params = dict(n_fft=int(dim_f * 2.5), dim_f=dim_f, dim_t=256,
                          compensate=1.0, primary="vocals")
            print(f"FALLBACK 未知 MDX 模型，按 dim_f={dim_f} 推测 "
                  f"n_fft={params['n_fft']}、补偿系数 1.0", flush=True)
            if segment != 256:
                with open(args.model, "rb") as f:
                    patched = patch_mdx_dim_t(f.read(), 256, segment)
                sess = make_session(patched, use_gpu, args.threads)
        print(f"MODEL {os.path.basename(args.model)} mdx n_fft={params['n_fft']} "
              f"dim_f={params['dim_f']} segment={segment} "
              f"overlap={0.25 if overlap is None else overlap}", flush=True)
        return separate_mdx(sess, mix, params, segment,
                            0.25 if overlap is None else overlap, progress)

    t0 = time.time()
    want_gpu = args.device in ("auto", "gpu")
    if want_gpu and "DmlExecutionProvider" not in ort.get_available_providers():
        print("FALLBACK 本机 ONNX Runtime 无 DirectML 执行提供者，改用 CPU", flush=True)
        want_gpu = False
    try:
        vocals = run_all(want_gpu)
    except Exception as e:
        if not want_gpu:
            print(f"ERROR 分离失败：{e}", flush=True)
            return 1
        print(f"FALLBACK GPU(DirectML) 推理失败（{e}），自动改用 CPU 重跑", flush=True)
        try:
            vocals = run_all(False)
        except Exception as e2:
            print(f"ERROR 分离失败：{e2}", flush=True)
            return 1

    inst = mix - vocals
    peaks = {}
    for name, stem in (("vocals", vocals), ("inst", inst)):
        peaks[name] = float(np.abs(stem).max()) if stem.size else 0.0
        print(f"PEAK {name} {peaks[name]:.4f}", flush=True)
    # 标准化：两轨共同增益，不改变人声/伴奏相对音量
    peak = max(peaks.values())
    gain = 1.0
    if args.normalize is True and peak > 0:
        gain = 0.99 / peak
    elif args.normalize is None and peak > 1.0:
        gain = 0.99 / peak  # 兼容旧行为：仅防爆音
    if gain != 1.0:
        vocals = vocals * np.float32(gain)
        inst = inst * np.float32(gain)
        print(f"GAIN {gain:.4f}", flush=True)

    try:
        if args.only in ("both", "vocals"):
            if not args.vocals:
                print("ERROR 缺少 --vocals 输出路径", flush=True)
                return 2
            if media_mode:
                encode_media(ffmpeg, vocals, args.vocals, fmt, args.wav_bitdepth)
            else:
                vocals.T.astype(np.float32).tofile(args.vocals)
        if args.only in ("both", "instrumental"):
            if not args.inst:
                print("ERROR 缺少 --inst 输出路径", flush=True)
                return 2
            if media_mode:
                encode_media(ffmpeg, inst, args.inst, fmt, args.wav_bitdepth)
            else:
                inst.T.astype(np.float32).tofile(args.inst)
    except Exception as e:
        print(f"ERROR {e}", flush=True)
        return 1
    print(f"DONE {time.time() - t0:.1f}", flush=True)
    return 0


if __name__ == "__main__":
    sys.exit(main())
