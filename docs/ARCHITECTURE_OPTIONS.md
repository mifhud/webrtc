# Arsitektur Broadcasting System — Analisis & Pilihan

> Dokumen ini menjelaskan 3 opsi arsitektur untuk sistem broadcasting dengan Admin Broadcaster (Go + Pion WebRTC).

---

## Konteks Sistem

```
┌──────────┐     RTP      ┌──────────────────┐     WebRTC      ┌─────────────┐
│ Media    │─────────────►│ Admin Broadcaster│───────────────►│ User        │
│ Sumber   │  10010/10011 │ (Go + Pion)      │   (SRTP)       │ Browser     │
│ (MP4/RTP)│              │                  │                │             │
└──────────┘              └──────────────────┘                └─────────────┘
```

**Komponen:**
- **Media Sumber**: File MP4 lokal (`video1.mp4`, `video2.mp4`) dan/atau stream RTP eksternal (Media A, Media B)
- **Service Broadcaster**: Menerima RTP stream di `192.168.18.22:10010` (video) dan `10011` (audio)
- **Admin Broadcaster**: Aplikasi Go menggunakan [Pion WebRTC](https://github.com/pion/webrtc)
- **User**: Browser client yang menerima stream via WebRTC (SRTP)
- **Admin UI**: `localhost:8000/admin` — dropdown pilih video
- **User UI**: `localhost:8000/user-broadcast`

---

## Opsi A: Admin sebagai RTP Producer + WebRTC Bridge

### Diagram Alur

```
MP4 File ──► Admin Broadcaster ──► Service Broadcaster ──► Admin Broadcaster ──► User
         (encode RTP)           (relay RTP)            (pull RTP)          (WebRTC)
              │                                                         ▲
              └─────────────────────────────────────────────────────────┘
                            (round-trip melalui Service Broadcaster)
```

### Cara Kerja

1. Admin Broadcaster membaca file MP4 secara lokal
2. Meng-encode konten MP4 menjadi paket RTP
3. Mengirimkan paket RTP ke Service Broadcaster (192.168.18.22:10010/10011)
4. Mengambil kembali paket RTP dari Service Broadcaster
5. Melakukan bridging RTP → WebRTC (SRTP) ke User Browser

### Keunggulan

| Aspek | Penjelasan |
|-------|-----------|
| **Central Hub** | Semua stream (lokal maupun eksternal) melewati Service Broadcaster — single source of truth |
| **Konsistensi** | Alur data seragam, tidak peduli sumbernya lokal atau eksternal |
| **Mixing Potensial** | Service Broadcaster bisa dikembangkan jadi mixer/SFU di masa depan |

### Kekurangan

| Aspek | Penjelasan |
|-------|-----------|
| **Latency Tinggi** | MP4 mengalami: decode → encode RTP → network ke Service BC → network balik → re-decode → WebRTC encode. Ada **2 network hop yang tidak perlu** untuk file lokal |
| **Kompleksitas Tinggi** | Admin menjadi monolith: file I/O, RTP muxing, RTP demuxing, WebRTC bridging — semua dalam satu komponen |
| **Testing Sulit** | Harus selalu menjalankan Service Broadcaster untuk test, bahkan untuk local file |
| **Operational Burden** | Admin tidak bisa berfungsi standalone; selalu bergantung pada Service Broadcaster |
| **Double Encode/Decode** | File lokal di-encode ke RTP, lalu di-decode lagi dari RTP — pemborosan CPU |

### Kapan Digunakan

- Hanya jika Service Broadcaster adalah **layer mixing/SFU yang wajib** dan semua stream **harus** melewatinya (misal: regulatory recording, central transcoding, atau kebijakan perusahaan)
- Tidak direkomendasikan untuk use case saat ini karena tidak ada kebutuhan mixing/recording

---

## Opsi B: Media Feeder Terpisah + Admin Bridge

### Diagram Alur

```
┌─────────────────┐         ┌──────────────────┐         ┌──────────────────┐
│ Media Feeder    │  RTP    │ Service          │  RTP    │ Admin            │  WebRTC  ┌────────┐
│ (go run main.go │────────►│ Broadcaster      │────────►│ Broadcaster      │─────────►│ User   │
│  video1.mp4)    │         │ (192.168.18.22)  │         │ (Bridge only)    │          │ Browser│
└─────────────────┘         └──────────────────┘         └──────────────────┘          └────────┘
        │                                                          ▲
        │ MP4 file lokal                                           │
        └──────────────────────────────────────────────────────────┘
                          (feeder terpisah dari admin)
```

### Cara Kerja

1. **Media Feeder** (aplikasi terpisah) membaca file MP4 lokal
2. Media Feeder meng-encode dan mengirim RTP ke Service Broadcaster
3. **Admin Broadcaster** (aplikasi terpisah) hanya mengambil RTP dari Service Broadcaster
4. Admin Broadcaster melakukan bridging ke WebRTC untuk User Browser

### Keunggulan

| Aspek | Penjelasan |
|-------|-----------|
| **Separation of Concerns** | Feeder dan Bridge adalah 2 komponen independen dengan tanggung jawab jelas |
| **Scalability** | Feeder bisa di-scale secara independen jika ada banyak file source di mesin berbeda |
| **Testing Isolasi** | Feeder (MP4→RTP) dan Bridge (RTP→WebRTC) bisa di-test terpisah |

### Kekurangan

| Aspek | Penjelasan |
|-------|-----------|
| **Latency Sama Jeleknya** | Sama seperti Opsi A, ada round-trip RTP yang tidak perlu untuk file lokal |
| **Operational Overhead** | Dua proses untuk manage, monitor, dan restart. Lebih kompleks operasionalnya |
| **Over-engineering** | Untuk hanya 2 file MP4, membuat feeder terpisah adalah ceremony tanpa nilai |
| **Deployment Lebih Rumit** | Harus deploy dan orkestrasi 2 aplikasi, bukan 1 |

### Kapan Digunakan

- **Large-scale production**: 50+ MP4 file di NAS dan fleet of feeders di banyak mesin
- **Distributed system**: Feeder berjalan di mesin berbeda (dekat file), Bridge di mesin berbeda (dekat user)
- **Overkill** untuk use case saat ini dengan hanya 2 file lokal

---

## Opsi C: Admin Langsung Serve Local MP4 + External RTP (REKOMENDASI)

### Diagram Alur

```
┌─────────────────────────────────────────────────────────────────────────────┐
│                           Admin Broadcaster (Go + Pion)                      │
│                                                                             │
│   ┌──────────────┐     ┌─────────────────────────────────────┐              │
│   │ Admin UI     │     │         MediaSource Interface        │              │
│   │ :8000/admin  │────►│  ┌────────────────────────────────┐ │              │
│   │ (dropdown)   │     │  │ LocalMP4Source                 │ │              │
│   └──────────────┘     │  │ • video1.mp4 ──► langsung ke   │ │              │
│                        │  │   Pion WebRTC track (no RTP)   │ │              │
│                        │  │ • video2.mp4 ──► tanpa network │ │              │
│                        │  │   hop, zero external dep       │ │              │
│                        │  └────────────────────────────────┘ │              │
│                        │  ┌────────────────────────────────┐ │              │
│                        │  │ RTPStreamSource                │ │              │
│   ┌──────────────┐     │  │ • Media A/B ──► ambil dari     │ │              │
│   │ Service      │     │  │   Service Broadcaster via RTP  │ │              │
│   │ Broadcaster  │────►│  │   lalu masuk ke WebRTC track   │ │              │
│   │ (External)   │     │  └────────────────────────────────┘ │              │
│   └──────────────┘     └──────────────────┬──────────────────┘              │
│                                           │                                 │
│                                           ▼                                 │
│                              ┌────────────────────┐                         │
│                              │ Pion WebRTC        │                         │
│                              │ PeerConnection     │                         │
│                              │ (track persist     │                         │
│                              │  across switches)  │                         │
│                              └─────────┬──────────┘                         │
└────────────────────────────────────────┼────────────────────────────────────┘
                                         │ SRTP
                                         ▼
                              ┌────────────────────┐
                              │ Browser User       │
                              │ :8000/user-broadcast│
                              └────────────────────┘
```

### Cara Kerja

1. **Admin Broadcaster** adalah **satu aplikasi Go** (`go run main.go`)
2. Memiliki **interface `MediaSource`** dengan 2 implementasi:
   - **`LocalMP4Source`**: Baca file MP4 lokal → decode langsung → masuk ke Pion WebRTC track
   - **`RTPStreamSource`**: Connect ke Service Broadcaster → ambil RTP → masuk ke Pion WebRTC track
3. **WebRTC PeerConnection dan track dibuat sekali** dan persist saat switching sumber
4. Admin pilih sumber dari dropdown → stop source lama → start source baru → user lihat video baru tanpa reconnect

### Keunggulan

| Aspek | Penjelasan |
|-------|-----------|
| **Latency Terbaik** | File lokal: langsung decode → Pion track → WebRTC. **Tanpa RTP encoding, tanpa network hop**. External source tetap pakai Service Broadcaster (cost yang wajar) |
| **Kompleksitas Moderat** | Interface `MediaSource` dengan 2 implementasi. Switching logic hanya `switchSource()` |
| **Scalability Baik** | File lokal scale dengan disk I/O (trivial). External sources scale dengan Service Broadcaster |
| **Testing Mudah** | `LocalMP4Source` bisa di-test dengan file lokal tanpa Service Broadcaster jalan. `RTPStreamSource` test dengan mock atau real Service Broadcaster |
| **Operational Simpel** | **Satu binary**. `go run .` langsung jalan. Tidak ada external dependency untuk local file playback |
| **Switching Seamless** | WebRTC track persist. User tidak perlu reconnect saat admin ganti video |

### Kekurangan / Risiko & Mitigasi

| Risiko | Dampak | Mitigasi |
|--------|--------|----------|
| **Track continuity saat switch** | Gap di video stream bisa freeze browser | Buffer beberapa frame terakhir; kirim keyframe segera dari sumber baru |
| **MP4 codec mismatch** | MP4 pakai H.264 tapi Pion track expect codec berbeda | Deteksi codec saat demux; transcode hanya jika perlu (Pion native support H.264) |
| **RTP source drop** | Service Broadcaster down, stream eksternal hilang | `monitorSource()` deteksi error → auto-fallback ke placeholder "no signal" |
| **Admin UI race condition** | Switching cepat saat source lama masih stopping | Gunakan mutex + `Context`-based cancellation yang clean |
| **Service Broadcaster tidak jalan saat testing** | `RTPStreamSource` panic jika tidak ada SB | Lazy connection — hanya kontak Service Broadcaster saat source dipilih. Local sources work tanpa external deps |

### Interface Design

```go
type MediaTrack struct {
    Video *webrtc.TrackLocalStaticSample
    Audio *webrtc.TrackLocalStaticSample
}

type MediaSource interface {
    // Start mulai mengirim media ke track yang diberikan
    // Return channel yang close saat source selesai atau error
    Start(videoTrack, audioTrack *webrtc.TrackLocalStaticSample) (<-chan error, error)
    
    // Stop menghentikan source dengan graceful
    Stop() error
    
    // Name return label human-readable (e.g., "video1.mp4", "Media A")
    Name() string
}
```

### Switching Logic (Pseudocode)

```go
func (a *Admin) SwitchSource(sourceName string) error {
    a.mu.Lock()
    defer a.mu.Unlock()

    // 1. Stop source yang sedang aktif
    if a.currentSource != nil {
        a.currentSource.Stop()
    }

    // 2. Pilih source baru
    var src MediaSource
    switch {
    case sourceName == "Media A" || sourceName == "Media B":
        src = NewRTPStreamSource(serviceBroadcasterAddr, sourceName)
    default:
        // video1, video2, dll.
        src = NewLocalMP4Source(sourceName + ".mp4")
    }

    // 3. Start feeding ke track yang sudah ada (track persist saat switch)
    errCh, err := src.Start(a.videoTrack, a.audioTrack)
    if err != nil {
        return err
    }

    a.currentSource = src
    go a.monitorSource(errCh) // handle stream end/error, fallback
    return nil
}
```

### Kapan Digunakan

- **Use case saat ini** — pilihan yang tepat!
- Campuran konten lokal (MP4) dan stream eksternal
- Optimasi untuk common path (file lokal) tanpa membebani dengan external path

---

## Perbandingan Ringkas

| Kriteria | Opsi A<br/>(Muter) | Opsi B<br/>(Terpisah) | Opsi C<br/>(Langsung) |
|----------|:------------------:|:----------------------:|:---------------------:|
| **Latency (Local MP4)** | ❌ Buruk | ❌ Buruk | ✅ Terbaik |
| **Latency (External RTP)** | ⚠️ Moderate | ⚠️ Moderate | ⚠️ Moderate |
| **Jumlah Komponen** | 1 (monolith) | 2 (feeder + bridge) | 1 (dengan interface) |
| **Kompleksitas Kode** | ❌ Tinggi | ⚠️ Sedang | ✅ Moderate |
| **Operational Overhead** | ❌ Butuh Service BC | ❌ Manage 2 proses | ✅ Satu binary |
| **Testing Ease** | ❌ Hard | ✅ Mudah (isolasi) | ✅ Mudah |
| **Switching Seamless** | ⚠️ Perlu reconnect | ⚠️ Perlu reconnect | ✅ Track persist |
| **Scalability** | ⚠️ Moderate | ✅ Baik (distributed) | ✅ Baik |
| **Cocok untuk Use Case** | ❌ Overkill | ❌ Overkill | ✅ Tepat |

---

## Rekomendasi Akhir

**Pilih Opsi C.**

Alasannya:
1. **Lowest latency** untuk kasus paling umum (file MP4 lokal)
2. **Single deployable** — tidak perlu manage multiple proses
3. **Clean abstraction** — `MediaSource` interface memungkinkan ekstensi mudah di masa depan
4. **Zero external dependency** untuk testing local file
5. **External stream tetap didukung** melalui Service Broadcaster seperti yang diinginkan
6. **User experience seamless** — switching video tanpa reconnect

---

*Dokumen ini dibuat berdasarkan analisis arsitektural untuk sistem broadcasting dengan Go, Pion WebRTC, dan RTP streams.*
