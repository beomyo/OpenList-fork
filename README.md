# OpenList Fork

基于 [OpenListTeam/OpenList](https://github.com/OpenListTeam/OpenList) 与
[OpenListTeam/OpenList-Frontend](https://github.com/OpenListTeam/OpenList-Frontend) 的个人分支，
集中放置上游没有的「视频缩略图 / 雪碧图」相关能力，其余功能保持上游行为。

## 目录

| 目录 | 说明 |
| --- | --- |
| `backend/` | Go 后端（含本次改动，`backend/public/dist` 是已构建好的前端产物） |
| `frontend/` | SolidJS 前端源码（Fork 功能页在 `src/pages/manage/video_scan/ForkPage.tsx`） |

## 本分支相对上游的改动

### 雪碧图改为按视频时长自动设计

不再需要填写「雪碧图最短时长」。固定 5 列，行数由时长决定：

| 时长 | 网格 | 帧数 |
| --- | --- | --- |
| < 30s | 5x1 | 5 |
| < 60s | 5x2 | 10 |
| < 90s | 5x3 | 15 |
| < 120s | 5x4 | 20 |
| ≥ 150s（含 120–150s 区间） | 5x5 | 25 |

每个视频都会同时产出普通缩略图与雪碧图（最短视频也有一张 5x1），
刮削的「是否已完成」判断也随之简化为两者都存在。

### 默认值与 UI

- 单格宽度固定 320px，设置项与页面输入框均已移除（写死，不再显示）。
- 同时处理的视频数默认 1，单视频并行抽帧默认 1（后端设置默认值与页面默认值一致）。
- 移除了 Fork 功能页顶部的各种警告提示（限流风险、日志开关提示、并发说明等）。

## 构建

需要 Go 1.25+，前端需要 Node 20+ 与 pnpm。

```bash
# 前端
cd frontend && pnpm install && pnpm build
# 把 frontend/dist 的内容放到 backend/public/dist

# 后端（前端产物会被嵌入二进制）
cd backend
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -tags jsoniter -o openlist.exe .
CGO_ENABLED=0 GOOS=linux   GOARCH=amd64 go build -tags jsoniter -o openlist .
```

## 发布

Release 里的 `openlist-fork-windows-amd64.zip` / `openlist-fork-linux-amd64.tar.gz`
（内含 AMD64 可执行文件与 SHA256 校验文件）已内置前端产物，解压即可运行。

## 许可

沿用上游的开源许可，详见 `backend/LICENSE` 与 `frontend/LICENSE`。
