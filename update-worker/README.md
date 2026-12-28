# 豆奶Toolkit 更新清单 Worker

软件内「检查更新」请求的接口：`GET https://dounai-toolkit-update.ea7heimao.workers.dev/`
返回 JSON：`{"version","notes","download_url","sha256"}`。

## 首次部署（需要 Cloudflare 账号登录态）

在能登录 Cloudflare 的环境里（免费版即可）：

```bash
cd update-worker
npx wrangler login     # 浏览器授权一次
npx wrangler deploy
```

部署成功后访问上面的地址，应返回当前清单 JSON。
软件里写死的接口地址就是这个（`update.go` 的 `updateManifestURL`），
Worker 名字 `dounai-toolkit-update` 不要改，改名地址就变了。

## 发新版时

1. 打包新版，上传下载包，算好完整包 zip 的 SHA256。
2. 改 `src/index.js` 里 `MANIFEST` 的 `version` / `notes` / `download_url` / `sha256`。
3. `npx wrangler deploy` 重新部署（缓存 5 分钟，最多 5 分钟后用户端生效）。

旧版软件启动静默检查或在设置页手动检查时，会弹窗提示新版本并打开下载链接。
