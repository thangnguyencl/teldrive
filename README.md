# Teldrive (bản fork `thangnguyencl`)

Teldrive là công cụ giúp quản lý và lưu trữ tệp trên Telegram thông qua tài khoản Telegram của bạn.
Bản fork này bổ sung đăng nhập bằng tài khoản/mật khẩu, giao diện tiếng Việt, sao lưu/khôi phục dữ liệu
và sửa luồng tải tệp. Mã nguồn:

- Máy chủ: https://github.com/thangnguyencl/teldrive
- Giao diện: https://github.com/thangnguyencl/teldrive-ui
- Docker image: `ghcr.io/thangnguyencl/teldrive:latest` (build tự động bởi GitHub Actions)

---

## 1. Tổng quan những thay đổi của bản fork

### 1.1. Đăng nhập bằng tên người dùng / mật khẩu và tạo quản trị viên lần đầu

- Thêm tùy chọn `jwt.password-auth` (mặc định `false` để tương thích ngược).
- Khi bật `password-auth = true`:
  - **Lần đầu chưa có người dùng nào**: giao diện hiển thị trình hướng dẫn tạo tài khoản quản trị
    (nhập tên đăng nhập, tên hiển thị, mật khẩu ≥ 8 ký tự) rồi xác thực Telegram một lần bằng QR hoặc mã OTP.
    Sau khi xác thực, máy chủ tạo tài khoản quản trị kèm mật khẩu đã băm (bcrypt) và lưu phiên Telegram
    để các lần sau không cần Telegram nữa.
  - **Các lần sau**: chỉ cần đăng nhập bằng tên người dùng và mật khẩu.
  - Các điểm cuối mới: `POST /api/auth/password/login`, `POST /api/auth/password/bootstrap`,
    `GET /api/auth/password/status`.
  - Khi bật chế độ này, `POST /api/auth/login` kiểu cũ (Telegram) bị từ chối với mã `409`.
- Bảng cơ sở dữ liệu: thêm cột `password_hash`, `password_changed_at` và bộ lọc duy nhất theo
  `lower(user_name)` cho người dùng có mật khẩu (migration `20260405120000_password_auth.sql`).

### 1.2. Giao diện tiếng Việt được đóng gói vào `ui/dist`

- Toàn bộ chuỗi hiển thị được dịch tập trung tại `src/i18n/vi.ts` và `src/i18n/file-browser.ts` trong repo `teldrive-ui`.
- GitHub Actions của `teldrive` luôn kéo bản `main` mới nhất của `teldrive-ui`, chạy `pnpm install` + `vite build`
  rồi chép toàn bộ thư mục `dist` vào `ui/dist` trước khi build Docker image (không dùng bản stub).
- Khi tự build bằng Dockerfile, hãy chép `dist` của `teldrive-ui` vào `ui/dist` trước khi chạy `docker build`.

### 1.3. Sao lưu và khôi phục dữ liệu (gói `.tar.gz`)

- Trang **Cài đặt → Sao lưu** trong giao diện cho phép:
  - **Xuất gói sao lưu (.tar.gz)** gồm:
    - `manifest.json`: `schema_version`, `exported_at`, `channel_ids`, `app_version`, `includes_secrets`;
    - `metadata.json`: cây thư mục, danh sách tệp, thông tin từng phần (parts/message_id + salt),
      kênh, tổng số thư mục/tệp/dung lượng (`has_db_dump` khi có dump) — **không** chứa `password_hash`,
      không chứa bảng `users`, `bots`, `kv`, `sessions`, `file_shares`, `events`, `uploads`, `scan_tasks`;
    - `CONFIG_README.txt`: ghi chú nội dung gói, các cấu hình cần khớp khi khôi phục sang bản cài mới
      (mặc định ẩn giá trị nhạy cảm; chỉ điền khi xuất với `include_secrets = true`);
    - `postgres.dump` (**tùy chọn**, bật ô "Kèm dump PostgreSQL"): bản dump SQL đầy đủ do `pg_dump`
      tạo — chứa mọi bảng/cột (kể cả `users.password_hash`, `files.topic_id`, `scan_tasks`,
      `channels`, `uploads`, `bots`, `kv`, `file_shares`, `events`) và giữ nguyên được chúng khi khôi phục.
  - **Xem trước và khôi phục**: đọc `manifest.json`, kiểm tra tương thích `schema_version`,
    tự động gán lại `user_id` theo quản trị viên đang đăng nhập, nạp thư mục cha trước con
    trong **một giao dịch cơ sở dữ liệu**, và trả về báo cáo số thư mục/tệp cùng danh sách
    `channel_id` cần quyền truy cập trên Telegram.
  - Giao diện hiển thị cảnh báo rõ nếu thiếu quyền truy cập kênh Telegram hoặc thiếu phiên Telegram.
- Các điểm cuối: `POST /api/backup/export`, `POST /api/backup/preview`, `POST /api/backup/import`.
  - `export` nhận `{"include_secrets": bool, "include_db_dump": bool}`. Khi `include_db_dump = true`,
    máy chủ chạy `pg_dump --inserts --no-owner --no-privileges` (có sẵn trong image nhờ `postgresql-client`)
    và thêm `postgres.dump` vào gói; nếu thiếu `pg_dump` sẽ trả lỗi 500 rõ ràng ("pg_dump binary not available...").
  - `import` nhận header `X-Restore-DB: 1` để nạp lại `postgres.dump` bằng `psql` (ON_ERROR_STOP=1) trước khi
    áp metadata; không gửi header thì chỉ metadata được áp dụng.
  - `preview` trả `has_db_dump`, `db_dump_size_bytes` và cảnh báo để giao diện hiển thị tùy chọn "Khôi phục kèm DB dump".

### 1.6. Ảnh hưởng từ bản fork gốc (tóm tắt)

- Cơ sở dữ liệu gốc của repo `thangnguyencl/teldrive` (fork từ `tgdrive`) có bảng `users`, `files`,
  `channels`, `uploads`, `bots`, `kv`, `file_shares`, `events`, `sessions`, `api_keys`, `periodic_jobs`;
  bản cài cũ (image `tuthanika` từng chạy) còn có thêm `scan_tasks` và cột `files.topic_id`/`channels.topic_id`.
  Gói **metadata** hiện **không** chứa các bảng/cột này (vốn không nằm trong cấu trúc `BundleMetadata`).
  Gói **có kèm `postgres.dump`** sẽ giữ được toàn bộ các bảng/cột trên và cả `password_hash`.

### 1.4. Sửa luồng tải / phát tệp (`mediaUrl` và `sharedMediaUrl`)

- Giao diện cũ gọi `/api/files/{id}/{tên-tệp}?hash=...&download=1`, trong khi máy chủ mới chỉ phục vụ
  `/api/files/{id}/content` (xác thực bằng cookie `access_token`) và
  `/api/shares/{id}/files/{fileId}/content` (cookie `share_token`).
- Đã sửa `mediaUrl` và `sharedMediaUrl` trong `src/utils/common.ts` (repo `teldrive-ui`) để dùng đúng
  đường dẫn mới; nút tải trong hộp xem trước cũng được sửa tương ứng.
- Kết quả: bấm tải tệp trả `200 OK` kèm `Content-Disposition: attachment` thay vì lỗi 404.

### 1.5. Đồng bộ migration

- Bổ sung đầy đủ các migration còn thiếu so với bản cài cũ (từ nhánh `dev1` của kho gốc):
  `20260305120000_auth_sessions_v2`, `20260307170000_api_keys`, `20260313110000_periodic_jobs`,
  `20260326125500_files_upsert_conflict_target`, `20260405120000_password_auth`.
- **Lưu ý quan trọng**: migration `auth_sessions_v2` sẽ `TRUNCATE bảng teldrive.sessions`.
  Nếu bản cài cũ của bạn chưa chạy migration này thì tất cả phiên Telegram đã lưu sẽ bị xoá —
  người dùng cần đăng nhập Telegram lại một lần. Hãy sao lưu cơ sở dữ liệu trước khi nâng cấp.
- Đã sửa lỗi truy vấn danh sách bot (Jet `alias:"bots.token"`) để `GET /api/users/config` trả về đủ bot sau khi thêm.

---

## 2. Cài đặt và cập nhật

### 2.1. Dùng Docker image build sẵn từ GitHub Actions / GHCR (khuyến nghị)

Ảnh mới được GitHub Actions build sau mỗi lần push vào nhánh `main` (workflow `build-docker.yml`),
có tag `latest`, `main`, `sha-<commit>`. Trên VPS chỉ cần pull:

```sh
cd /root/teldrive
docker compose pull teldrive
docker compose up -d --no-deps teldrive
```


Không cần tự biên dịch trên VPS (máy yếu có thể bị OOM khi build Go/Docker). Workflow
`.github/workflows/build-docker.yml` tự động build image `linux/amd64` mỗi khi `main` thay đổi và đẩy lên
`ghcr.io/thangnguyencl/teldrive:latest` (kèm tag `main` và `sha-<commit>`).

`docker-compose.yml` mẫu (giữ nguyên cổng hiện tại, volume, mạng và các dịch vụ khác):

```yaml
services:
  teldrive:
    image: ghcr.io/thangnguyencl/teldrive:latest
    restart: always
    container_name: teldrive
    networks:
      - postgres
    volumes:
      - ./config.toml:/config.toml:ro
      - ./storage.db:/storage.db:rw
    ports:
      - "8081:8080"
    depends_on:
      db:
        condition: service_healthy

  db:
    image: groonga/pgroonga:latest-alpine-17
    container_name: postgres_db
    restart: always
    networks:
      - postgres
    environment:
      - POSTGRES_USER=teldrive
      - POSTGRES_PASSWORD=your_password
      - POSTGRES_DB=postgres
    volumes:
      - postgres_data:/var/lib/postgresql/data
    healthcheck:
      test: ["CMD", "pg_isready", "-U", "teldrive", "-d", "postgres"]
      interval: 10s
      timeout: 5s
      retries: 10
      start_period: 10s

networks:
  postgres:
    external: true

volumes:
  postgres_data:
    external: true
```

Cập nhật lên bản mới (chỉ lại container `teldrive`, không đụng cơ sở dữ liệu):

```sh
cd /root/teldrive
docker compose pull teldrive
docker compose up -d --no-deps teldrive
docker logs teldrive --tail 30
```

Nếu máy chủ chưa đăng nhập GHCR (image private) thì đăng nhập trước:

```sh
echo <GH_TOKEN> | docker login ghcr.io -u thangnguyencl --password-stdin
```

> **Chỉ pull image, không build trên VPS**: máy VPS 2GB RAM không đủ để biên dịch Go trong Docker
> (đã gặp lỗi `signal: killed` khi build). Hãy để GitHub Actions build và chỉ `docker compose pull`.

### 2.2. Cấu hình `config.toml` và biến môi trường quan trọng

```toml
[db]
data-source = "postgres://teldrive:your_password@postgres_db/postgres?sslmode=disable"

[jwt]
password-auth = true               # bật đăng nhập bằng tên người dùng / mật khẩu
allowed-users = ["ten_telegram"]   # danh sách username Telegram được phép (để trống = cho phép tất cả)
secret = "..."                     # khóa ký JWT — KHÔNG đổi khi nâng cấp nếu còn phiên cũ
session-time = "30d"               # hoặc "24h"

[tg.uploads]
encryption-key = "..."             # khóa mã hóa tệp đã tải lên — PHẢI giữ nguyên khi nâng cấp

[tg]
app-id = 38468988
app-hash = "1a92c95b7c6034d7fe1c40f81e900f9b"
```

- Có thể đặt qua biến môi trường: `TELDRIVE_JWT_PASSWORD_AUTH=true`, `TELDRIVE_JWT_SECRET=...`,
  `TELDRIVE_DB_DATA_SOURCE=...`, `TELDRIVE_TG_UPLOADS_ENCRYPTION_KEY=...`.
- **Giữ nguyên** `jwt.secret`, `tg.uploads.encryption-key`, `tg.app-id`/`app-hash` và toàn bộ phiên Telegram
  trong cơ sở dữ liệu khi nâng cấp để không mất dữ liệu hoặc phải đăng nhập lại.
- Bật `password-auth = true` khi cơ sở dữ liệu **đã có người dùng** mà người dùng chưa có `password_hash`
  thì họ sẽ không đăng nhập bằng mật khẩu được — xem mục 2.3.
- **Không đụng cổng 443, Xray, 3x-ui hay các dịch vụ khác**: teldrive chỉ dùng cổng riêng (ví dụ `8081`)
  và mạng Docker `postgres`. Chỉ thao tác container `teldrive` và `postgres_db` của bạn.

### 2.3. Xử lý tài khoản cũ chưa có `password_hash`

Sau khi nâng cấp, tài khoản cũ tồn tại trong bảng `teldrive.users` nhưng `password_hash` là `NULL`.
Có hai cách:

**Cách A — đặt mật khẩu bằng bcrypt cho tài khoản hiện có (nhanh, giữ nguyên dữ liệu):**

1. Tạo hash bcrypt cost 12 (ví dụ ngay trên VPS):

```sh
PASS='MatKhauTam123'
HASH=$(python3 -c "import crypt,sys; print(crypt.crypt(sys.argv[1], crypt.mksalt(crypt.METHOD_BLOWFISH, rounds=4096)))" "$PASS")
echo "$HASH"   # dạng $2b$12$...
```

2. Cập nhật vào cơ sở dữ liệu:

```sh
docker exec postgres_db psql -U teldrive -d postgres -v h="$HASH" \
  -c "UPDATE teldrive.users SET password_hash = :'h', password_changed_at = timezone('utc'::text, now()), updated_at = timezone('utc'::text, now()) WHERE user_name = 'ten_dang_nhap';"
```

3. Đăng nhập bằng tên người dùng (không phân biệt hoa thường) và mật khẩu vừa đặt.

> Lưu ý: để đăng nhập bằng mật khẩu thành công, cơ sở dữ liệu cần có ít nhất một phiên Telegram
> trong `teldrive.sessions` (máy chủ dùng phiên đó để gọi Telegram). Nếu bảng `sessions` trống
> (ví dụ sau migration `auth_sessions_v2`), hãy đăng nhập Telegram qua giao diện một lần khi
> `password-auth = false`, hoặc khôi phục phiên từ bản sao lưu cũ.

**Cách B — tạo tài khoản mới từ đầu bằng trình hướng dẫn bootstrap:**

1. Sao lưu cơ sở dữ liệu (mục 3).
2. Xoá dữ liệu tài khoản cũ: `sessions`, `api_keys`, `bots`, `channels`, `scan_tasks`, `users`
   (bảng `files` không có khóa ngoại tới `users` nên **vẫn giữ nguyên tệp**).
3. Đặt `password-auth = true`, khởi động lại, mở giao diện ở tab ẩn danh và làm theo wizard
   "Tạo tài khoản quản trị" (xác thực Telegram một lần bằng QR/OTP).

### 2.4. Kiểm tra sau khi nâng cấp

```sh
docker ps --format "{{.Names}} {{.Status}}"                  # teldrive + postgres_db đều Up/healthy
docker logs teldrive --tail 30                                # không thấy lỗi migration / crash
curl -s http://127.0.0.1:8081/api/auth/password/status       # {"enabled":true,"hasUsers":true,"bootstrapRequired":false}
curl -s -o /dev/null -w "%{http_code}\n" http://127.0.0.1:8081/   # 200
```

Kiểm tra dữ liệu:

```sh
docker exec postgres_db psql -U teldrive -d postgres -tAc \
  "SELECT (SELECT count(*) FROM teldrive.files) AS files, (SELECT count(*) FROM teldrive.users) AS users, (SELECT count(*) FROM teldrive.sessions) AS sessions, (SELECT count(*) FROM teldrive.bots) AS bots;"
```

Trên giao diện: đăng nhập → mở My Drive (thấy danh sách tệp) → bấm tải một tệp để xác nhận trả về tệp
(không còn lỗi 404) → vào **Cài đặt → Sao lưu** thử xuất gói `.tar.gz` → **Cài đặt → Tài khoản** kiểm tra bot/kênh.

---

## 3. Sao lưu và khôi phục

### 3.1. Sao lưu

**A. Qua giao diện (khuyến nghị cho việc chuyển sang bản cài mới):**

- **Cài đặt → Sao lưu → "Xuất gói sao lưu (.tar.gz)"**: tải gói gồm `manifest.json`, `metadata.json`,
  `CONFIG_README.txt`. Gói không chứa mật khẩu hay khóa bí mật.
- Lưu ý phiên bản `pg_dump`: client phải cùng hoặc mới hơn bản chính của PostgreSQL server (ví dụ server 17 cần
  `postgresql17-client`); image đã cài `postgresql17-client` trên `alpine:3.22`. Nếu server khác bản chính, đổi
  gói client trong Dockerfile tương ứng. Khi lệch phiên bản, export sẽ báo lỗi 500 kèm thông báo
  `pg_dump: error: aborting because of server version mismatch`.
- Ô **"Kèm dump cơ sở dữ liệu PostgreSQL (postgres.dump)"** (mặc định tắt): thêm file dump SQL đầy đủ do `pg_dump` tạo.
  **Lưu ý dung lượng**: dump chứa toàn bộ bảng (users, files kèm parts, channels, uploads, bots, kv, file_shares,
  events, scan_tasks...); với DB hiện tại ~200 tệp/1 kênh gói metadata ~20 KB còn gói kèm dump có thể lên hàng trăm KB
  đến vài MB (và tăng theo số bản ghi `scan_tasks`/`job`). Việc xuất sẽ mất thêm vài giây vì chạy `pg_dump`.
- Khi tải gói, giao diện đặt `Content-Type: application/octet-stream` và giữ tên `teldrive-backup-YYYYMMDD-HHMMSS.tar.gz`
  để Chrome Android/trình quản lý file không tự giải nén hay đổi tên thành `.tar`.
- Gói có thể khôi phục sang bản cài Teldrive khác; khi khôi phục, dữ liệu được gán cho quản trị viên
  đang đăng nhập ở bản cài đích (`user_id` tự động gán lại). Tệp được tham chiếu theo
  `channel_id` + message id trên Telegram, vì vậy **bản cài đích phải có quyền truy cập các kênh
  Telegram được liệt kê** (tài khoản Telegram của quản trị viên đích phải là thành viên có quyền đọc các kênh đó).

**Khôi phục kèm DB dump:** nếu gói có `postgres.dump`, giao diện hiện tùy chọn **"Khôi phục kèm DB dump (ghi đè CSDL hiện tại)"**;
khi bật, máy chủ nhận header `X-Restore-DB: 1`, chạy `psql --set ON_ERROR_STOP=1 --no-owner --no-privileges --dbname <DB>` với nội dung
`postgres.dump` (giữ nguyên `password_hash`, `scan_tasks`, `topic_id`), sau đó mới áp metadata. Không bật thì chỉ metadata được nạp.
Có thể khôi phục thủ công ngoài giao diện: `docker exec -i postgres_db psql -U teldrive -d postgres --set ON_ERROR_STOP=1 < postgres.dump`
(trích từ gói: `tar -xzf teldrive-backup-....tar.gz postgres.dump`).

**B. Sao lưu toàn bộ cơ sở dữ liệu (khuyến nghị trước mọi thao tác nâng cấp/reset):**

```sh
TS=$(date +%Y%m%d-%H%M)
BK=/root/backup-teldrive-$TS
mkdir -p "$BK"
docker exec postgres_db pg_dump -U teldrive -d postgres -Fc > "$BK/postgres.dump"
docker exec postgres_db pg_dump -U teldrive -d postgres --inserts > "$BK/postgres-inserts.sql"
cp /root/teldrive/docker-compose.yml /root/teldrive/config.toml "$BK/"
ls -la "$BK"
```

Kiểm tra bản dump hợp lệ: `docker exec -i postgres_db pg_restore -l < "$BK/postgres.dump" | head`.

### 3.2. Khôi phục toàn bộ cơ sở dữ liệu

```sh
BK=/root/backup-teldrive-YYYYMMDD-HHMM
docker stop teldrive
docker exec -i postgres_db pg_restore -U teldrive -d postgres --clean --if-exists --no-owner < "$BK/postgres.dump"
docker start teldrive
docker logs teldrive --tail 30
```

### 3.3. Lưu ý khi chuyển sang bản cài mới

- Gói `.tar.gz` chỉ chứa metadata (cây thư mục, thông tin tệp, parts/message_id). Dữ liệu tệp thật nằm
  trên Telegram; bản cài mới phải dùng tài khoản Telegram có quyền với các `channel_id` trong gói.
- Khi xem trước gói, giao diện sẽ báo "Không có quyền truy cập kênh" hoặc "Không có phiên Telegram"
  nếu thiếu — hãy thêm bot/kênh hoặc đăng nhập Telegram trước khi khôi phục.
- Nếu gói được xuất **không kèm bí mật** (`include_secrets = false`), cần cấu hình thủ công
  `tg.uploads.encryption-key` trên bản cài đích để giải mã tệp đã mã hóa.

---

## 4. Rollback nhanh về bản cũ

Giả sử bản sao lưu trước khi nâng cấp nằm ở `/root/backup-teldrive-<thời-điểm>`:

```sh
BK=/root/backup-teldrive-YYYYMMDD-HHMM

# 1) Đưa cấu hình và compose về bản cũ
cp "$BK/docker-compose.yml" /root/teldrive/docker-compose.yml
cp "$BK/config.toml" /root/teldrive/config.toml

# 2) Khôi phục cơ sở dữ liệu về trạng thái trước nâng cấp
docker stop teldrive
docker exec -i postgres_db pg_restore -U teldrive -d postgres --clean --if-exists --no-owner < "$BK/postgres.dump"

# 3) Chạy lại image cũ (compose trỏ tới image cũ trong $BK/docker-compose.yml)
cd /root/teldrive
docker compose up -d --no-deps teldrive
docker logs teldrive --tail 30
```

Nếu image cũ đã bị xoá khỏi máy, nạp lại từ bản lưu (nếu có `image-*.tar` trong thư mục backup:
`docker load -i "$BK/image-tuthanika.tar"` rồi làm bước 3). Trong bản cài chuẩn hiện tại, image cũ là
`ghcr.io/tuthanika/teldrive:latest` (trước đó đã được gắn nhãn backup `teldrive:rollback-20270101-0619`).

> Luôn kiểm tra `docker ps` và `docker logs teldrive --tail 50` sau khi rollback; không đụng tới
> PostgreSQL bên ngoài (dữ liệu thuộc `postgres_data`) hay các dịch vụ Xray/3x-ui/443.

---

## 5. Ghi chú vận hành

- Máy VPS cần hệ điều hành đủ RAM cho Go runtime bình thường (~200–400MB khi chạy); **không** build trên máy.
- Container `teldrive` chỉ dùng volume `./config.toml` (chỉ đọc) và `./storage.db`; dữ liệu chính nằm ở `postgres_db`.
- Đổi mật khẩu tạm/đăng xuất khẩn cấp: xoá `teldrive.sessions` + `teldrive.users` (nếu muốn tạo lại quản trị viên
  qua wizard) hoặc đặt lại `password_hash` bằng bcrypt như trên.
- Loại bỏ tiếng Anh thừa trong tài liệu gốc chỉ áp dụng cho README này; nhật ký máy chủ vẫn hiển thị tiếng Anh chuẩn.
