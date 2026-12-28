"""引擎管线单测：STFT 往返、分块几何。用 venv python 运行。"""
import numpy as np
import separator as S


def test_roundtrip_bandlimited():
    t = np.arange(S.CHUNK) / 44100
    sig = (0.4 * np.sin(2 * np.pi * 440 * t) + 0.3 * np.sin(2 * np.pi * 1000 * t + 0.5)).astype(np.float32)
    chunk = np.stack([sig, sig * 0.8])
    back = S.istft(S.stft(chunk))
    c = slice(S.TRIM, S.TRIM + S.GEN)
    assert np.abs(back[:, c] - chunk[:, c]).max() < 1e-5


def test_geometry():
    assert S.CHUNK == S.HOP * (S.DIM_T - 1) == 261120
    assert S.GEN == S.CHUNK - 2 * S.TRIM == 253440
    spec = S.stft(np.zeros((2, S.CHUNK), dtype=np.float32))
    assert spec.shape == (1, 4, S.DIM_F, S.DIM_T)


if __name__ == "__main__":
    test_roundtrip_bandlimited()
    test_geometry()
    print("separator tests ok")
