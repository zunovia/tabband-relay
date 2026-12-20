# studio-relay

PC で動く ACE Music（公式）に、同じ Wi-Fi のスマホのアプリ TABband からつなぐための小さな中継です。
ACE Music は自分の PC（127.0.0.1）でしか待ち受けず、ログインもありません。この中継は、合言葉（ペアリング）と暗号化（TLS）で守った口を LAN に開き、許可した API だけを ACE Music へ渡します。ACE Music 本体には手を入れません。

- 中継は常駐しません。窓を閉じるか Ctrl+C で止まります（サービス登録・自動起動なし）。
- ACE Music の起動・停止・設定の変更はしません（`/api/shutdown`・`/api/settings`・モデルの道などは通しません）。
- モデルの重みは扱いません。ACE Music は公式の手順で入れてください。

## 使い方（Windows）

1. 初回だけ `build.bat` をダブルクリック（Go が要ります。この計画では `..\.tools\go` を使います）。`dist\` に実行ファイルができます。
2. PC で ACE Music を起動しておきます。
3. `start.bat` をダブルクリック。窓に QR コードとペアリングの文字列が出ます（10 分有効・1 回だけ）。初回は Windows のファイアウォールの確認が出るので、プライベート ネットワークを許可します。
4. スマホの TABband の「PC」タブで QR を読むか、文字列を貼ります。

macOS・Linux は `./build.sh` のあと `./start.sh`。

`dist/` には中継（`studio-relay-<OS>-<CPU>`）と `THIRD-PARTY-NOTICES`（使っている部品のライセンス文）ができます。開発用の模擬サーバー（`mockace`。名前に ACE を含むため）は `dist/dev/` に分けてあり、配り物には入れません。

## PC のアドレスが変わったとき（「PC に届きません」と出る）

ルーターの再起動・DHCP の更新・Wi-Fi と有線の切り替えで、PC の IP アドレスが変わることがあります。アプリは QR を読んだときのアドレスを覚えているので、変わると届かなくなります。

1. PC で `start.bat`（`studio-relay serve --pair`）を起こし、QR を出し直します。
2. アプリの「PC」タブから、新しい QR をもう一度読む（または文字列を貼る）。**同じ PC の QR なら、端末は増えず**、アプリの持っているトークンが新しいものに置き換わります（古いトークンはその時点で使えなくなります）。別の PC の QR なら、置き換える前にアプリが確認を出します。
3. 中継の窓には、ペアリングの窓が開いている間にアドレスが変わると「QR を出し直してください」と 1 行出ます。LAN のアドレスが 1 つも無い（機内モードなど）ときは QR を出さず、その旨を表示します。

**ルーターで PC のアドレスを固定する（DHCP 予約・固定 IP）と、この手間がなくなります。** ルーターの設定画面で、この PC の MAC アドレスに毎回同じ IP を割り当てる「DHCP 予約」（機種により「静的 DHCP」「アドレス予約」）を勧めます。

仕組み：アプリは QR の符号に、いま持っているトークンを添えて送ります（`POST /relay/v1/pair` の `replace_token`）。中継は「符号が正しい」かつ「そのトークンが登録済みの端末のもの」のときだけ、その端末のトークンを置き換えます。符号が無い・違うときは何も変わらず、トークンが登録外なら今までどおり新しい端末として足します。置き換えのあとの取り消し（`revoke`）も、いつもどおり次の要求から効きます。

## コマンド

```
studio-relay serve [--listen ADDR] [--upstream URL] [--pair] [--config DIR] [--log-level info]
studio-relay devices             登録した端末の一覧
studio-relay revoke <id>         端末の登録を取り消す
studio-relay reset [--yes]       証明書を作り直し、全端末の登録を消す（ピンが変わるので全端末でペアリングし直し）
studio-relay version
```

- `--listen` を省くと、23800〜23809 の空いているポートで、すべての LAN の口で待ち受けます。`127.0.0.1:23850` のように特定のアドレスにすると、表示とペアリングの QR もそのアドレスになります。
- `--upstream` を省くと、127.0.0.1 の 23765〜23784 で ACE Music（`/api/identity` が `"service":"acemusic"`）を探します。指定は 127.0.0.1・::1・localhost だけ受け付けます。
- `--pair` を付けるか、登録した端末が 0 台のとき、ペアリングの窓を開きます。
- 設定は `--config` か、OS の設定フォルダ（Windows は `%APPDATA%\studio-relay`）：`cert.pem`・`key.pem`・`devices.json`・`relay_id`。

## 守り

| 項目 | 中身 |
|---|---|
| 暗号 | TLS 1.3 だけ。自己署名の ECDSA P-256（10 年）。端末は証明書の公開鍵（SubjectPublicKeyInfo）の SHA-256 をピン留めする |
| ペアリング | 128 bit の符号・10 分・1 回限り・試行 5 回。端末は 256 bit のトークンを受け取り、中継はその SHA-256 だけを保存 |
| 認証 | `/relay/v1/status` と `/api/*` は `Authorization: Bearer <トークン>`。失敗は接続元ごとに 10 分で 20 回まで、超えると 10 分 429 |
| 相手 | 接続元が loopback・プライベート（10/8・172.16/12・192.168/16）・100.64/10・リンクローカル・ULA 以外なら、TLS の前に切る |
| 通す道 | 曲を作る・進みを読む・音を取る・曲一覧・アップロードなど、許可表の道だけ（`internal/proxy/allow.go`）。転送時に Host を 127.0.0.1 にし、ヘッダーは許可リストだけ渡す。Set-Cookie は返さない |
| 大きさ | JSON 64 KiB、アップロード 300 MB、ペアリングの本文 4 KiB、ヘッダー 16 KiB |
| ログ | 方法・道（クエリなし）・状態・時間・接続元だけ。トークン・符号・本文は出さない |

ペアリングのやり直し（アドレス変更時）は上の節のとおり、符号とトークンの両方が正しいときだけ端末を置き換えます。

鍵と証明書の公開鍵が合わないときは、黙って作り直さず（ピンが変わるため）止まって `reset` を案内します。

## 開発

```
. ../.tools/env.sh        # この計画の Go（bash）
gofmt -l . ; go vet ./... ; go test ./... -count=1
```

- `cmd/mockace` は ACE Music の模擬サーバー（127.0.0.1 だけ）。API の違いは `internal/mockace` のパッケージコメント。楽譜つき生成・段の進み・`--audiocpp`（楽譜に対応しない経路の模擬）に対応。
- `start-mock.bat`／`.sh`：模擬サーバーを 23790 で起こし、その前に中継を立てる（設定は `../.tools/relay-dev-config`）。本物の ACE Music（23765）とはぶつかりません。
- 端末と共有の試験値は `../testvectors/`。

Apache-2.0 の ACE Music V1 Flash の API を使いますが、そのコードは含みません。

## ライセンス

- この中継自身は **Apache License 2.0**（`LICENSE`）。著作権の表記は `NOTICE`（Copyright 2026 Sur Communication Inc.）。配るときは `LICENSE`・`NOTICE`・`THIRD-PARTY-NOTICES` を実行ファイルと一緒に渡します。
- 使っている第三者の部品（github.com/boombuler/barcode＝MIT、Go の標準ライブラリ＝BSD 系）のライセンス文は `THIRD-PARTY-NOTICES` にあります。`build.sh`／`build.bat` が、`LICENSE`・`NOTICE` とあわせて `dist/` に同梱します。
- 開発用の `mockace` は配り物に入れません（名前に ACE を含むため。`dist/dev/` に分けています）。
