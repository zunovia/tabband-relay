# TABband relay (studio-relay)

A small relay that lets the Android app **TABband** on your phone use **ACE Music** running on your own PC, over your home or office Wi-Fi.

- **Download:** [Releases](https://github.com/zunovia/tabband-relay/releases/latest) — pick the zip for your PC (Windows / macOS / Linux), unzip it, and run `start.bat` (Windows) or `./start.sh` (macOS, Linux).
- **Setup guide:** https://surc.online/apps/tabband/setup/
- **Privacy policy:** https://surc.online/apps/tabband/privacy/

The relay does not stay resident: closing the window (or Ctrl+C) stops it. It talks TLS 1.3 to paired phones only (pinned certificate, one-time pairing code), accepts connections only from private networks, and passes on only the requests needed to make and play songs. It does not change ACE Music's settings or handle model weights. ACE Music is separate software by another developer (https://acemusic.ai).

## 日本語

スマホのアプリ **TABband** から、同じ Wi-Fi にある自分の PC の **ACE Music** を使うための小さな中継です。

- **ダウンロード：** [Releases](https://github.com/zunovia/tabband-relay/releases/latest) から PC に合う zip（Windows・macOS・Linux）を選んで展開し、`start.bat`（Windows）か `./start.sh`（macOS・Linux）を起動します。
- **使い方：** https://surc.online/apps/tabband/setup/
- **プライバシーポリシー：** https://surc.online/apps/tabband/privacy/

中継は常駐しません（窓を閉じるか Ctrl+C で止まります）。詳しい仕組みとコマンドは [studio-relay/README.md](studio-relay/README.md)（日本語）にあります。

## Build from source

Needs Go 1.27 or newer.

```
cd studio-relay
go test ./...
sh build.sh        # or build.bat on Windows; output goes to dist/
```

`testvectors/` holds test values shared with the app's tests.

## License

Apache License 2.0 — see [LICENSE](LICENSE) and [studio-relay/NOTICE](studio-relay/NOTICE). Third-party licenses: [studio-relay/THIRD-PARTY-NOTICES](studio-relay/THIRD-PARTY-NOTICES).

© 2026 Sur Communication Inc.
