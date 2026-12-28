// 豆奶Toolkit 更新清单 Worker
// 软件启动/手动检查更新时 GET 本地址，返回最新版本清单 JSON。
// 发新版时：改下面 MANIFEST 的 version/notes/download_url/sha256，
// 然后在 update-worker/ 目录运行 `npx wrangler deploy` 重新部署即可。

const MANIFEST = {
  version: "v2.2.10",
  notes: "v2.2.10：滚轮闪退修复（nil map）；输入框文字切换/滚动不抽；质量拉条红条与圆钮细节恢复。覆盖 exe 即可，engines/models 不动。",
  // v2.2.10 exe 小包 Google Drive 文件直链（anyone reader，软件内下载自动转 uc 直下）。
  // 部署提醒：本文件改完需重新部署 Worker 清单才生效（wrangler deploy 或后台替换代码），version/notes/download_url/sha256 四项一起更新。
  download_url: "https://example.com/dounai-toolkit-update.zip",
  // 下载包（exe 小包 zip）的 SHA256，发新版时同步更新（打包后计算）。
  sha256: "1b8d1941b1074870c1c3a20b60c8cbbf62c88ae0d7a6fc9bed13b2e435aebd2f",
};

export default {
  async fetch(request) {
    if (request.method !== "GET" && request.method !== "HEAD") {
      return new Response("Method Not Allowed", { status: 405 });
    }
    return new Response(JSON.stringify(MANIFEST), {
      headers: {
        "Content-Type": "application/json; charset=utf-8",
        // 清单可缓存 5 分钟，减轻请求量；发新版后最多 5 分钟生效。
        "Cache-Control": "public, max-age=300",
      },
    });
  },
};
