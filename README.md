# Payment Adapter Principal — Tes Skill Backend Developer

Simulasi alur pembayaran tagihan: **channel → Adapter Principal → Mock Principal**, dengan hasil final lewat HTTP response langsung atau callback. Ditulis dengan Go dan PostgreSQL, semua data fiktif.

Prinsip utamanya: **database yang menjaga kebenaran, bukan kode Go.**

- Unique index mencegah pembayaran ganda.
- `UPDATE ... WHERE status = 'PENDING'` mencegah status final tertimpa.

Keduanya tetap benar walaupun banyak request datang bersamaan.

## Struktur

```
cmd/adapter/            Adapter Principal: payment API, retry, dan callback (satu aplikasi)
cmd/mock/               Mock Principal (aplikasi HTTP terpisah)
internal/payment/       model, repository (SQL), service (alur bisnis), status (ApplyFinalStatus),
                        principal (HTTP client), handler (HTTP)
internal/mock/          logika mock: idempotent per reference, mode perilaku, kirim callback
internal/signature/     HMAC-SHA256 untuk callback
internal/config/        baca env + file .env sederhana
db/schema.sql           skema database
db/seed.sql             seed data fiktif (1 outlet, 2 tagihan @ Rp60.000)
test/                   test end-to-end untuk 7 skenario wajib
```

## Prasyarat

- Go 1.25 atau lebih baru
- PostgreSQL (lokal)

## 1. Siapkan database

Buat dua database: satu untuk menjalankan aplikasi, satu khusus untuk test. Database test dikosongkan ulang di setiap skenario.

```bash
createdb adapter_dev
createdb adapter_test
psql -d adapter_dev -f db/schema.sql
psql -d adapter_dev -f db/seed.sql
psql -d adapter_test -f db/schema.sql
```

Kalau memakai pgAdmin, buka Query Tool di tiap database, buka file `db/schema.sql`, lalu tekan F5. Lakukan hal yang sama untuk `db/seed.sql` di `adapter_dev`. Test akan memasang skema sendiri kalau `adapter_test` masih kosong.

`db/seed.sql` mengosongkan semua tabel sebelum mengisi ulang, jadi bisa dipakai untuk me-reset data dev.

## 2. Konfigurasi

Salin `.env.example` menjadi `.env`, lalu sesuaikan user dan password PostgreSQL. Adapter, mock, dan test membaca `.env` secara otomatis. Environment variable yang sudah di-set tidak ditimpa.

| Variabel | Default | Keterangan |
| --- | --- | --- |
| `DATABASE_URL` | wajib | Database adapter |
| `TEST_DATABASE_URL` | wajib untuk test | Database test |
| `CALLBACK_SECRET` | wajib | Secret HMAC, harus sama di adapter dan mock |
| `ADAPTER_ADDR` | `:8080` | Alamat adapter |
| `PRINCIPAL_BASE_URL` | `http://localhost:9090` | Alamat mock principal |
| `PRINCIPAL_TIMEOUT` | `2s` | Timeout HTTP adapter → principal |
| `MOCK_ADDR` | `:9090` | Alamat mock |
| `ADAPTER_CALLBACK_URL` | `http://localhost:8080/callbacks/principal` | Tujuan callback dari mock |
| `MOCK_TIMEOUT_SLEEP` | `5s` | Lama mock diam di mode `timeout_after_record`; harus lebih besar dari `PRINCIPAL_TIMEOUT` |

## 3. Menjalankan

Jalankan dari root repo, di dua terminal:

```bash
go run ./cmd/mock
go run ./cmd/adapter
```

### Contoh request

Di PowerShell, pakai `curl.exe` (bukan alias `curl`) dan escape tanda kutip sesuai PowerShell.

```bash
# Payment request (token dan tagihan dari db/seed.sql)
curl -X POST http://localhost:8080/payments \
  -H "Authorization: Bearer test-token-outlet-001" \
  -H "Idempotency-Key: pay-001" \
  -d '{"billId":"BILL-001","amount":60000}'
# -> 201 {"transactionId":"TRX-...","status":"SUCCESS"}

# Request yang sama lagi -> 200 dengan transactionId yang sama (replay)
# Key sama, payload beda -> 409

# Atur perilaku mock per tagihan: success | failed | pending | timeout_after_record | hold
curl -X POST http://localhost:9090/mock/behaviors -d '{"billId":"BILL-002","mode":"pending"}'

# Minta mock mengirim (ulang) callback bertanda tangan ke adapter
curl -X POST http://localhost:9090/mock/callbacks \
  -d '{"reference":"TRX-...","status":"SUCCESS","eventId":"EVT-001"}'

# Retry transaksi PENDING dengan reference yang sama
curl -X POST http://localhost:8080/payments/TRX-.../retry -H "Authorization: Bearer test-token-outlet-001"

# Jumlah pembayaran yang diproses mock
curl http://localhost:9090/principal/stats
```

## 4. Menjalankan test

```bash
go test -race ./...
```

Test butuh `TEST_DATABASE_URL`, yang bisa diisi lewat `.env`. Kalau variabel ini kosong, test di-skip. Setiap skenario:

1. mengosongkan tabel dan mengisi seed baru;
2. menjalankan adapter dan mock sebagai server HTTP sungguhan (`httptest`);
3. memeriksa status transaksi, jumlah transisi ke status final, dan jumlah pembayaran di mock.

| Skenario | Test | Yang dibuktikan |
| --- | --- | --- |
| 1. Duplicate dan conflict | `TestScenario1_IdempotencyDuplicateAndConflict` | 2 request bersamaan → transactionId sama, mock = 1; key sama untuk BILL-002 / amount beda → 409 |
| 2. Tagihan sama, key berbeda | `TestScenario2_SameBillDifferentKey` | 2 request bersamaan → 1 diterima, 1 ditolak 409; transaksi = 1; mock = 1 |
| 3. Timeout setelah tercatat | `TestScenario3_TimeoutAfterPaymentRecorded` | PENDING setelah timeout; retry dengan reference awal → SUCCESS; mock = 1; transisi = 1 |
| 4. Concurrent callbacks | `TestScenario4_ConcurrentCallbacks` | 2 callback FAILED bersamaan → FAILED, transisi = 1; callback ulang dari mock → 2xx tanpa perubahan |
| 5. Callback sebelum response | `TestScenario5_CallbackBeforeHTTPResponse` | Response PENDING ditahan; callback SUCCESS lebih dulu; PENDING yang terlambat tidak menimpa |
| 6. Callback tidak sah / konflik | `TestScenario6_InvalidOrConflictingCallback` | Signature salah 401, reference asing 404, amount beda 422 tanpa perubahan; FAILED setelah SUCCESS → status tetap, konflik tercatat |
| 7. Amount / token tidak sah | `TestScenario7_InvalidAmountOrToken` | Semua ditolak; transaksi = 0; mock = 0 |

Untuk demo, concurrency test payment request ada di **skenario 1** (dan 2), dan concurrency test callback ada di **skenario 4**. Request "bersamaan" dibuat dengan garis start: semua goroutine menunggu satu channel yang ditutup sekaligus (`runConcurrently` di `test/helpers_test.go`).

## Bagaimana idempotency mencegah duplicate payment

Ada dua lapis pengaman. Keduanya ada di database, bukan di memori aplikasi.

**1. Unique constraint**

```sql
UNIQUE (outlet_id, idempotency_key)                 -- key berlaku per outlet
UNIQUE INDEX ... (bill_id) WHERE status IN ('PENDING','SUCCESS')  -- satu transaksi aktif per tagihan
```

Pengecekan "sudah ada atau belum" di kode Go tidak atomik: dua goroutine bisa sama-sama melihat "belum ada" lalu sama-sama menyimpan. Unique index tetap benar walaupun request datang bersamaan, bahkan dari beberapa instance aplikasi.

Transaksi FAILED dikecualikan dari index tagihan. Uangnya tidak berpindah, jadi tagihan boleh dibayar lagi dengan key baru.

**2. `INSERT ... ON CONFLICT DO NOTHING RETURNING id`**

Ketika dua request identik datang bersamaan:

1. Keduanya lolos validasi, lalu keduanya mencoba INSERT.
2. Dalam mode READ COMMITTED, INSERT kedua **menunggu** INSERT pertama commit, lalu tidak mengembalikan baris karena bentrok.
3. Request yang INSERT-nya berhasil adalah **pemenang**. Hanya pemenang yang memanggil principal.
4. Request yang kalah mencari transaksi berdasarkan (outlet, key):
   - ketemu dengan hash payload yang sama → kembalikan transactionId yang sama (replay, 200);
   - hash berbeda → 409;
   - tidak ketemu → yang tertabrak adalah aturan satu tagihan → 409.

Hash payload dihitung dari field yang sudah di-parse (`sha256(billId|amount)`), bukan dari raw body. Spasi atau urutan field JSON yang berbeda tidak dianggap sebagai payload berbeda.

Key yang sudah pernah dipakai juga dicek **sebelum** validasi tagihan. Karena itu key sama dengan amount berbeda menghasilkan 409 (skenario 1), sedangkan key baru dengan amount salah menghasilkan 422 (skenario 7).

**3. Mock principal juga idempoten per reference**

Mock mencatat pembayaran per reference di bawah satu mutex. Reference yang sama dengan payload sama mengembalikan hasil yang sudah tercatat tanpa pembayaran baru. Payload berbeda ditolak. Retry setelah timeout aman karena memakai reference yang sama.

## Aturan status dan callback

- Transaksi disimpan PENDING dan **di-commit sebelum** principal dipanggil. Tidak ada database transaction atau lock yang terbuka selama menunggu HTTP.
- **Timeout bukan kegagalan.** Status tetap PENDING sampai ada hasil final dari callback atau response retry.
- Semua hasil final (response langsung, response retry, callback) masuk lewat satu fungsi, `ApplyFinalStatus`. Dalam **satu database transaction**:
  1. Hasil PENDING diabaikan, jadi response terlambat tidak menimpa status final.
  2. `UPDATE transactions SET status = $new WHERE id = $id AND status = 'PENDING'`.
  3. `RowsAffected = 1` → pemenang, tulis status history.
  4. `RowsAffected = 0` → baca status sekarang:
     - sama → duplikat, tidak ada perubahan;
     - berbeda → dicatat di `status_conflicts` untuk ditinjau, status tetap.
- Callback divalidasi **sebelum** menyentuh status:
  1. HMAC-SHA256 dari raw body, dibandingkan dengan `hmac.Equal`;
  2. reference dikenal;
  3. amount sama dengan transaksi.
- Callback sah yang duplikat atau konflik tetap dibalas **200**, supaya principal tidak mengirim ulang tanpa henti.

## Endpoint

| Aplikasi | Method dan path | Keterangan |
| --- | --- | --- |
| Adapter | `POST /payments` | Header `Authorization: Bearer <token>`, `Idempotency-Key`. 201 baru, 200 replay |
| Adapter | `POST /payments/{id}/retry` | Kirim ulang transaksi PENDING dengan reference yang sama |
| Adapter | `POST /callbacks/principal` | Header `X-Signature` (hex HMAC-SHA256 dari raw body) |
| Mock | `POST /principal/payments` | Kontrak principal |
| Mock | `GET /principal/stats` | Jumlah pembayaran yang diproses |
| Mock | `POST /mock/behaviors` | Atur mode per `billId` |
| Mock | `POST /mock/release` | Lepas response yang ditahan (mode `hold`) |
| Mock | `POST /mock/callbacks` | Kirim (ulang) callback bertanda tangan ke adapter |

## Batasan dan pengembangan berikutnya

- Retry dipicu lewat endpoint. Di production, jalur ini dipanggil scheduler rekonsiliasi untuk transaksi PENDING yang terlalu lama.
- Event callback tidak disimpan per `eventId`. Duplikat dideteksi dari status, dan yang dicatat hanya konflik. Tabel event dengan `UNIQUE (event_id)` berguna untuk audit.
- Mock menyimpan data di memori, jadi hanya untuk satu instance. Adapter aman untuk banyak instance karena semua jaminan ada di PostgreSQL.
- Token outlet disimpan apa adanya karena ini test token. Di production yang disimpan adalah hash-nya.
