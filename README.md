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

### 复制可选「排重」（按大小 + 时长）

右键复制时勾选「排重：跳过目标中已有的相同视频」才会生效，不勾选时复制逻辑完全不变。

- 复制前递归收集目标文件夹（含所有子文件夹）里的全部视频，按文件大小建立索引
- 源视频在目标里找到**大小完全一致、时长也一致**的视频时直接跳过，文件名和目录可以不同
- 时长优先用本地流式代理读 MP4/AVI 头解析（大 MP4 只读 moov），失败再回退 ffprobe；容差 0.6 秒
- 大小一致但时长不同（例如时长差 1 秒以上的不同版本）仍会正常复制
- 一次请求多选复制时只扫描一遍目标目录，索引构建期间任务显示「collecting destination videos for dedup」

### 雪碧图改为按视频时长自动设计

不再需要填写「雪碧图最短时长」。固定 5 列，行数由时长决定：

| 时长 | 网格 | 帧数 |
| --- | --- | --- |
| < 30s | 5x1 | 5 |
| < 60s | 5x2 | 10 |
| < 90s | 5x3 | 15 |
| < 120s | 5x4 | 20 |
| ≥ 120s（含 150s 以上） | 5x5 | 25 |

每个视频都会同时产出普通缩略图与雪碧图（最短视频也有一张 5x1），
刮削的「是否已完成」判断也随之简化为两者都存在。

### 传输任务的自动重试与实时速度

- 新增设置项「复制失败重试次数」「移动失败重试次数」（设置 → 流量，默认 2，填 0 表示不重试）。
  次数在任务创建时读取，修改后只影响之后新建的任务。
- 任务列表显示每个文件的实时速度与「已传 / 总量」；运行中页面顶部汇总进行中任务数、总速度与总进度。
- 速度按驱动实际从源读出的字节计算（滑动平均），不依赖各存储的进度回调粒度；
  已完成的任务仍显示「总量 / 耗时」的平均速度。
- 复制排重跳过的任务状态显示「已跳过」而不是「完成」，汇总里单独统计跳过数量。

### 复制后缩略图自动补生成

复制视频时优先顺带生成缩略图，但生成速度远慢于复制。为避免缩略图把复制 worker 堵住：

- 缩略图队列满时不再等待，视频先照常复制完成；
- 该视频会记入待补清单（`data/video_thumb_pending.json`），后台按 1/5/15 分钟退避
  从目标文件自动重新生成，成功后移出清单；
- 补生成重试次数由「Fork 功能 → 高级设置 → 缩略图补生成重试次数」控制，0 表示不限；
- 生成失败（例如临时文件读取失败）同样走这条路径，不会让复制任务失败。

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
