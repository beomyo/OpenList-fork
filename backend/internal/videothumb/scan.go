package videothumb

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	log "github.com/sirupsen/logrus"
)

// ScanOptions 一次文件夹刮削的参数。
type ScanOptions struct {
	// Root 要刮削的文件夹（OpenList 虚拟路径）。
	Root string
	// CacheRoot 缩略图缓存根（虚拟路径）；为空时使用设置里的值。
	CacheRoot string
	// ReadMode 覆盖读取方式；为空时使用设置里的值。
	ReadMode string
	// Workers 同时处理的视频数；0 时使用设置里的值。
	Workers int
	// DecodeWorkers 单视频并行抽帧数；0 时使用设置里的值。
	DecodeWorkers int
	// Rate 每个文件夹每秒最多处理多少个视频（0 表示不限制）。
	// 源目录与缓存目录共用同一个预算。
	Rate float64
	// RetryFailed 为 true 时重新扫描失败清单里的视频。
	RetryFailed bool
	// Compress 为 false 时跳过上传前的 caesium 压缩（缺省压缩）。
	Compress bool
	// ThrottleRetryMinutes >0 时：被上游限流后等待这么多分钟再重试；
	// 为 0 时改为直接暂停任务，等待用户点「继续」。
	ThrottleRetryMinutes float64
}

// Stats 进度统计。字段通过原子操作更新，可在任务运行期间任意读取。
type Stats struct {
	FoldersScanned atomic.Int64
	DirsQueued     atomic.Int64
	VideosFound    atomic.Int64
	Pending        atomic.Int64
	Succeeded      atomic.Int64
	Skipped        atomic.Int64
	Failed         atomic.Int64
	BytesIn        atomic.Int64 // 读取方式为 temp 时累计下载字节
	// Queued 当前等待处理的视频数（已入队、尚未开始或正在排队），
	// Active 当前正在处理的视频数。用来给前端展示队列细节。
	Queued atomic.Int64
	Active atomic.Int64
	// TotalTasks 扫描阶段收集到的待处理视频总数。
	TotalTasks atomic.Int64
	// Done 处理阶段真正结束的视频数（成功 + 跳过 + 失败，不含限流暂停）。
	// 扫描阶段的跳过不计入，否则进度会超过 100%。
	Done atomic.Int64
}

// ScanState 是状态快照，展示给前端。
type ScanState struct {
	Running        bool   `json:"running"`
	Root           string `json:"root"`
	CacheRoot      string `json:"cache_root"`
	ReadMode       string `json:"read_mode"`
	Width          int    `json:"width"`
	Workers        int    `json:"workers"`
	DecodeWorkers  int    `json:"decode_workers"`
	FoldersScanned int64  `json:"folders_scanned"`
	VideosFound    int64  `json:"videos_found"`
	Pending        int64  `json:"pending"`
	Succeeded      int64  `json:"succeeded"`
	Skipped        int64  `json:"skipped"`
	Failed         int64  `json:"failed"`
	Current        string `json:"current"`
	StartedAt      string `json:"started_at"`
	ElapsedSeconds int64  `json:"elapsed_seconds"`
	Finished       bool   `json:"finished"`
	Canceled       bool   `json:"canceled"`
	Error          string `json:"error"`

	// 限流相关：Paused 为 true 时任务保持运行但不再开始新视频。
	Paused            bool    `json:"paused"`
	PausedUntil       string  `json:"paused_until,omitempty"`
	PausedReason      string  `json:"paused_reason,omitempty"`
	Throttled         int64   `json:"throttled"`
	ThrottleRetryMins float64 `json:"throttle_retry_minutes"`

	// 队列与细化进度（用于界面实时展示）。
	Queued        int64   `json:"queued"`
	Active        int64   `json:"active"`
	TotalTasks    int64   `json:"total_tasks"`
	BytesIn       int64   `json:"bytes_in"`
	Processed     int64   `json:"processed"` // 已处理（成功+跳过+失败）
	Rate          float64 `json:"rate"`      // 每秒处理视频数
	Compress      bool    `json:"compress"`
	CurrentPhase  string  `json:"current_phase"`  // scanning / processing / done
	ETA           int64   `json:"eta_seconds"`    // 预计剩余秒数，0 表示无法估算
	CurrentStage  string  `json:"current_stage"`  // 当前视频阶段：read/frame/sprite/upload
	CurrentFrame  int     `json:"current_frame"`  // 当前视频已抽取的帧数
	CurrentFrames int     `json:"current_frames"` // 当前视频需要抽取的总帧数
}

type scanRunner struct {
	opts    ScanOptions
	cfg     Config
	limiter *ScanRateLimiter
	stats   Stats
	started time.Time
	cancel  context.CancelFunc
	done    chan struct{}
	current atomic.Value // string
	// 当前视频所处的处理阶段，用于前端展示细化进度。
	phaseMu    sync.Mutex
	curPhase   string
	framesDone int
	framesAll  int

	// 限流处理：paused 时主循环停止派发新任务；resumeCh 用来唤醒。
	pauseMu     sync.Mutex
	paused      bool
	pausedUntil time.Time
	pauseReason string
	resumeCh    chan struct{}
	throttled   atomic.Int64
	finished    atomic.Bool
	canceled    atomic.Bool
	errMu       sync.Mutex
	errMsg      string
}

var (
	currentRunnerMu sync.Mutex
	currentRunner   *scanRunner
	// lastRunner 保留最近一次任务，供前端在任务结束后继续读取结果。
	lastRunner *scanRunner
)

// StartScan 启动一个后台刮削任务；已有任务运行时返回错误。
// 返回后立即通过 State 读取进度。
func StartScan(opts ScanOptions) (*ScanState, error) {
	cfg := LoadConfig()
	if opts.ReadMode != "" {
		cfg.ScanReadMode = normalizeReadMode(opts.ReadMode)
	}
	if opts.CacheRoot != "" {
		cfg.CacheRoot = opts.CacheRoot
	}
	if opts.Workers > 0 {
		cfg.ImageWorkers = clampInt(opts.Workers, 1, 16)
	}
	if opts.DecodeWorkers > 0 {
		cfg.DecodeWorkers = clampInt(opts.DecodeWorkers, 1, 16)
	}
	if strings.TrimSpace(cfg.CacheRoot) == "" {
		return nil, fmt.Errorf("未配置视频缩略图缓存根")
	}
	if _, err := MirrorDir(cfg.CacheRoot, "/"); err != nil {
		return nil, err
	}
	root := utilsFixPath(opts.Root)
	if root == "/" {
		return nil, fmt.Errorf("请选择一个具体的文件夹，不能是整个根目录")
	}
	if isUnderCacheRoot(cfg.CacheRoot, root) {
		return nil, fmt.Errorf("所选文件夹位于缩略图缓存根内")
	}
	if _, _, err := resolveMirror(cfg, root); err != nil {
		return nil, err
	}
	if _, err := ResolveFFmpeg(cfg); err != nil {
		return nil, err
	}

	if opts.ThrottleRetryMinutes < 0 {
		opts.ThrottleRetryMinutes = cfg.ScanThrottleMins
	}
	ConfigureCompression(opts.Compress)

	ctx, cancel := context.WithCancel(context.Background())
	runner := &scanRunner{
		opts: opts,
		cfg:  cfg,
		// 列目录用后台设置里的扫描限速（次/秒），与「每秒处理视频数」无关。
		limiter:  NewScanRateLimiter(cfg.ScanRate),
		started:  time.Now(),
		cancel:   cancel,
		done:     make(chan struct{}),
		resumeCh: make(chan struct{}, 1),
	}
	runner.current.Store("")

	currentRunnerMu.Lock()
	if currentRunner != nil && !currentRunner.finished.Load() {
		currentRunnerMu.Unlock()
		cancel()
		return nil, fmt.Errorf("已有刮削任务在运行，请先停止")
	}
	lastRunner = currentRunner
	currentRunner = runner
	currentRunnerMu.Unlock()

	go runner.run(ctx)
	return runner.State(), nil
}

// StopScan 取消正在运行的刮削任务。
func StopScan() bool {
	currentRunnerMu.Lock()
	runner := currentRunner
	currentRunnerMu.Unlock()
	if runner == nil || runner.finished.Load() {
		return false
	}
	runner.cancel()
	return true
}

// CurrentState 返回当前（或最近一次）任务状态；没有任务时返回 nil。
func CurrentState() *ScanState {
	currentRunnerMu.Lock()
	runner := currentRunner
	if runner == nil {
		runner = lastRunner
	}
	currentRunnerMu.Unlock()
	if runner == nil {
		return nil
	}
	return runner.State()
}

func (r *scanRunner) State() *ScanState {
	cur, _ := r.current.Load().(string)
	errMsg := ""
	r.errMu.Lock()
	errMsg = r.errMsg
	r.errMu.Unlock()
	r.pauseMu.Lock()
	paused := r.paused
	reason := r.pauseReason
	until := ""
	if !r.pausedUntil.IsZero() {
		until = r.pausedUntil.Format(time.RFC3339)
	}
	r.pauseMu.Unlock()
	elapsed := int64(time.Since(r.started).Seconds())
	processed := r.stats.Done.Load()
	var rate float64
	if elapsed > 0 {
		rate = float64(processed) / float64(elapsed)
	}
	// ETA：只按「已处理 / 总任务」推导；扫描阶段或总数为 0 时留空。
	var eta int64
	phase := "scanning"
	total := r.stats.TotalTasks.Load()
	if total > 0 {
		phase = "processing"
		if processed > 0 && rate > 0 && !r.finished.Load() {
			remaining := total - processed
			if remaining < 0 {
				remaining = 0
			}
			eta = int64(float64(remaining) / rate)
			if eta < 0 {
				eta = 0
			}
		}
	}
	if r.finished.Load() {
		phase = "done"
		eta = 0
	}
	stage, frameDone, frameTotal := r.phase()
	return &ScanState{
		Running:           !r.finished.Load(),
		Root:              r.opts.Root,
		CacheRoot:         r.cfg.CacheRoot,
		ReadMode:          r.cfg.ScanReadMode,
		Width:             r.cfg.Width,
		Workers:           r.cfg.ImageWorkers,
		DecodeWorkers:     r.cfg.DecodeWorkers,
		FoldersScanned:    r.stats.FoldersScanned.Load(),
		VideosFound:       r.stats.VideosFound.Load(),
		Pending:           r.stats.Pending.Load(),
		Succeeded:         r.stats.Succeeded.Load(),
		Skipped:           r.stats.Skipped.Load(),
		Failed:            r.stats.Failed.Load(),
		Current:           cur,
		StartedAt:         r.started.Format(time.RFC3339),
		ElapsedSeconds:    elapsed,
		Finished:          r.finished.Load(),
		Canceled:          r.canceled.Load(),
		Error:             errMsg,
		Paused:            paused,
		PausedUntil:       until,
		PausedReason:      reason,
		Throttled:         r.throttled.Load(),
		ThrottleRetryMins: r.opts.ThrottleRetryMinutes,
		Queued:            r.stats.Queued.Load(),
		Active:            r.stats.Active.Load(),
		TotalTasks:        total,
		BytesIn:           r.stats.BytesIn.Load(),
		Processed:         processed,
		Rate:              rate,
		Compress:          r.opts.Compress,
		CurrentPhase:      phase,
		ETA:               eta,
		CurrentStage:      stage,
		CurrentFrame:      frameDone,
		CurrentFrames:     frameTotal,
	}
}

func (r *scanRunner) setCurrent(s string) {
	r.current.Store(s)
	r.setPhase("read", 0, 0)
}

// setPhase 更新当前视频的处理阶段与抽帧进度。
func (r *scanRunner) setPhase(phase string, done, total int) {
	r.phaseMu.Lock()
	r.curPhase = phase
	r.framesDone = done
	r.framesAll = total
	r.phaseMu.Unlock()
}

func (r *scanRunner) phase() (string, int, int) {
	r.phaseMu.Lock()
	defer r.phaseMu.Unlock()
	return r.curPhase, r.framesDone, r.framesAll
}

func (r *scanRunner) setErr(err error) {
	r.errMu.Lock()
	r.errMsg = err.Error()
	r.errMu.Unlock()
}

// recordErr 只记录第一条错误，后续失败不覆盖。
func (r *scanRunner) recordErr(err error) {
	r.errMu.Lock()
	if r.errMsg == "" {
		r.errMsg = err.Error()
	}
	r.errMu.Unlock()
}

// run 是任务主体：先扫描目录收集视频，再按并发处理。
func (r *scanRunner) run(ctx context.Context) {
	defer func() {
		r.finished.Store(true)
		close(r.done)
		Failures().Count() // 确保失败清单已落盘
		// 任务结束后保留最近一次任务供前端读取最终结果；下一次扫描由
		// StartScan 自己判断是否仍在运行，这里不再清空，否则页面会立刻
		// 变回「空闲」并丢失最后的成功/失败统计。
		currentRunnerMu.Lock()
		if currentRunner == r {
			currentRunner = nil
			lastRunner = r
		}
		currentRunnerMu.Unlock()
		log.Infof("[videoscan] 任务结束：成功 %d，失败 %d，跳过 %d，用时 %s",
			r.stats.Succeeded.Load(), r.stats.Failed.Load(), r.stats.Skipped.Load(),
			time.Since(r.started).Truncate(time.Second))
	}()

	videos, err := r.scan(ctx)
	if err != nil {
		if ctx.Err() != nil {
			r.canceled.Store(true)
			return
		}
		r.setErr(err)
		log.Warnf("[videoscan] 扫描失败：%v", err)
		return
	}
	r.stats.TotalTasks.Store(int64(len(videos)))
	log.Infof("[videoscan] 扫描完成，找到 %d 个视频，开始生成", len(videos))
	if err := r.processAll(ctx, videos); err != nil && ctx.Err() == nil {
		r.setErr(err)
	}
	if ctx.Err() != nil {
		r.canceled.Store(true)
	}
}

// videoTask 一个待处理视频。
type videoTask struct {
	Path string // 源视频虚拟路径
	Dir  string // 源目录虚拟路径
	Name string // 视频文件名
	Size int64
}

// scan 递归列出目录，把需要处理的视频收集起来（串行，受限速约束）。
func (r *scanRunner) scan(ctx context.Context) ([]videoTask, error) {
	var tasks []videoTask
	cacheCache := map[string]map[string]int64{}
	type dirItem struct{ dir string }
	queue := []dirItem{{dir: utilsFixPath(r.opts.Root)}}
	seen := map[string]bool{}

	for len(queue) > 0 {
		if ctx.Err() != nil {
			return tasks, ctx.Err()
		}
		item := queue[0]
		queue = queue[1:]
		if seen[item.dir] {
			continue
		}
		seen[item.dir] = true

		objs, err := ListDir(ctx, r.limiter, item.dir)
		if err != nil {
			if ctx.Err() != nil {
				return tasks, ctx.Err()
			}
			// 单个目录失败不中止整体，记录后继续。
			log.Warnf("[videoscan] 列目录失败 %s：%v", item.dir, err)
			continue
		}
		entries, ok := cacheCache[item.dir]
		if !ok {
			entries, err = ListCacheDir(ctx, r.limiter, r.cfg, item.dir)
			if err != nil {
				log.Debugf("[videoscan] 列缓存目录失败 %s：%v", item.dir, err)
				entries = map[string]int64{}
			}
			cacheCache[item.dir] = entries
		}

		r.stats.FoldersScanned.Add(1)
		for _, obj := range objs {
			name := obj.GetName()
			if obj.IsDir() {
				if shouldSkipDir(name) {
					continue
				}
				sub := path.Join(item.dir, name)
				if isUnderCacheRoot(r.cfg.CacheRoot, sub) {
					continue
				}
				queue = append(queue, dirItem{dir: sub})
				continue
			}
			if !isVideoObj(obj) {
				continue
			}
			if r.shouldSkip(item.dir, name, obj.GetSize(), entries) {
				r.stats.Skipped.Add(1)
				continue
			}
			r.stats.VideosFound.Add(1)
			tasks = append(tasks, videoTask{
				Path: path.Join(item.dir, name),
				Dir:  item.dir,
				Name: name,
				Size: obj.GetSize(),
			})
		}
		// 定期释放缓存目录名表，避免超大目录树占用过多内存。
		if len(cacheCache) > 10000 {
			cacheCache = map[string]map[string]int64{}
		}
	}
	return tasks, nil
}

// hasDurationPrefixed 判断缓存目录里是否存在带时长前缀、且包含 needle 的文件。
// 例如 needle 为 "b.mp4.jpg" 时匹配 "00.01.00_b.mp4.jpg"，
// 为 "b.mp4~" 时匹配 "00.01.00_b.mp4~5x2.jpg"。
func hasDurationPrefixed(entries map[string]int64, needle string) bool {
	for fileName, size := range entries {
		if size == 0 {
			continue
		}
		if durationPrefixRe.MatchString(fileName) && strings.Contains(fileName, needle) {
			return true
		}
	}
	return false
}

// shouldSkip 判断视频是否已有目标文件、是否在失败清单、是否时长不足。
func (r *scanRunner) shouldSkip(dir, name string, size int64, entries map[string]int64) bool {
	duration := DurationFromName(name)
	thumbName, spriteName, _, _, _ := ArtifactNames(name, duration)
	needThumb := !existsNonzero(entries, thumbName)
	needSprite := !existsNonzero(entries, spriteName)
	// 源文件名通常没有 HH.MM.SS_ 前缀，真正的产物名要等探测出时长后才知道，
	// 形如 00.05.12_<name>.jpg。这里按前缀模式匹配一遍，否则第二次扫描会把
	// 已完成的视频再读一遍时长，白白多一轮上游请求。
	if duration <= 0 {
		if needThumb {
			needThumb = !hasDurationPrefixed(entries, name+".jpg")
		}
		if needSprite {
			needSprite = !hasDurationPrefixed(entries, name+"~")
		}
	}
	if !needThumb && !needSprite {
		return true
	}
	// 雪碧图与缩略图始终成对生成（最短视频也有 5x1），
	// 只有缩略图、缺雪碧图时仍需处理。
	if !r.opts.RetryFailed && Failures().Has(path.Join(dir, name)) {
		return true
	}
	return false
}

// processAll 按并发处理所有视频。
func (r *scanRunner) processAll(ctx context.Context, tasks []videoTask) error {
	workers := r.cfg.ImageWorkers
	if workers < 1 {
		workers = 1
	}
	jobs := make(chan videoTask)
	var wg sync.WaitGroup
	var rateMu sync.Mutex
	var lastStart time.Time
	if r.opts.Rate > 0 {
		lastStart = time.Now()
	}
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for task := range jobs {
				if ctx.Err() != nil {
					return
				}
				// 被限流暂停时，已经派发到 worker 的视频也要停下来，
				// 否则暂停期间仍会继续打上游接口。
				if !r.waitWhilePaused(ctx) {
					return
				}
				// 视频级限速：按开始处理的时间点排队。
				if r.opts.Rate > 0 {
					rateMu.Lock()
					if !lastStart.IsZero() {
						next := lastStart.Add(time.Duration(float64(time.Second) / r.opts.Rate))
						if wait := time.Until(next); wait > 0 {
							rateMu.Unlock()
							t := time.NewTimer(wait)
							select {
							case <-ctx.Done():
								t.Stop()
								return
							case <-t.C:
							}
							rateMu.Lock()
						}
					}
					lastStart = time.Now()
					rateMu.Unlock()
				}
				r.stats.Pending.Add(-1)
				r.stats.Queued.Add(-1)
				r.stats.Active.Add(1)
				r.setCurrent(task.Name)
				err := r.processVideo(ctx, task)
				r.stats.Active.Add(-1)
				if err != nil {
					if ctx.Err() != nil {
						return
					}
					if IsThrottleError(err) {
						// 限流暂停导致的失败不计入失败数，恢复后会重新扫描到。
						r.reportThrottle(ctx, err)
					} else {
						r.stats.Failed.Add(1)
						r.stats.Done.Add(1)
					}
					log.Warnf("[videoscan] %s 失败：%v", task.Path, err)
					// 记住第一条错误，任务结束时展示出来；
					// 单个视频失败不应让整个任务看起来成功了。
					r.recordErr(err)
				} else {
					r.stats.Done.Add(1)
				}
			}
		}()
	}

	for _, task := range tasks {
		if ctx.Err() != nil {
			break
		}
		if !r.waitWhilePaused(ctx) {
			break
		}
		r.stats.Pending.Add(1)
		r.stats.Queued.Add(1)
		select {
		case jobs <- task:
		case <-ctx.Done():
		}
	}
	close(jobs)
	wg.Wait()
	return nil
}

// processVideo 处理单个视频：读取时长 → 抽帧 → 拼雪碧图 → 上传。
func (r *scanRunner) processVideo(ctx context.Context, task videoTask) (err error) {
	started := time.Now()
	defer func() {
		// 与脚本一致：每个视频至少占用一点时间，避免连续快速切换文件触发风控。
		if minSecs := r.cfg.ScanMinVideoSecs; minSecs > 0 {
			if remain := time.Duration(minSecs * float64(time.Second)); time.Since(started) < remain {
				select {
				case <-ctx.Done():
				case <-time.After(remain - time.Since(started)):
				}
			}
		}
	}()

	// 任务被取消（停止/关闭）或被限流暂停时，当前视频的报错不是真实失败，
	// 不能写进失败清单，否则下次会被误跳过。
	recordFailure := func(reason, message string) {
		if ctx.Err() != nil || IsThrottleError(errors.New(message)) {
			return
		}
		Failures().Add(task.Path, reason, message)
	}

	duration := DurationFromName(task.Name)
	src, release, err := r.openSource(ctx, task)
	if err != nil {
		reason := classifyError(err)
		if reason == "unknown" {
			// 打开源失败通常是存储能力/配置问题，归为 noframe 便于排查。
			reason = "noframe"
		}
		recordFailure(reason, err.Error())
		return err
	}
	defer release()

	// AVI 里有 ffmpeg 无法解码的编码（默认 CUVC）时直接跳过，不要先去取时长：
	// 这类文件往往几十 GB，取时长会把任务卡满超时。
	if r.cfg.ScanReadMode != ReadModeTemp {
		if skipped, reason := r.skipUnsupportedAVI(ctx, task); skipped {
			log.Infof("[videoscan] 跳过 %s：%s", task.Path, reason)
			Failures().Remove(task.Path)
			r.stats.Skipped.Add(1)
			return nil
		}
	}

	if duration <= 0 {
		// ffprobe 直连 115 CDN 时会发起整文件 GET（哪怕文件头就有 moov），
		// 3GB+ 的文件等于顺序下载，必然超时。这里改用本地 RangeReader 代理：
		// OpenList 已经持有正确的请求头，并且只按 ffprobe 请求的范围读取。
		d, perr := r.probeDuration(ctx, task, src)
		if perr != nil {
			recordFailure(classifyError(perr), perr.Error())
			return perr
		}
		duration = d
	}
	if duration <= 0 {
		err = videoError("noframe", "无法获取视频时长", nil)
		recordFailure("noframe", err.Error())
		return err
	}

	thumbName, spriteName, cols, rows, frames := ArtifactNames(task.Name, duration)
	entries, lerr := ListCacheDir(ctx, r.limiter, r.cfg, task.Dir)
	if lerr != nil {
		entries = map[string]int64{}
	}
	needThumb := !existsNonzero(entries, thumbName)
	needSprite := !existsNonzero(entries, spriteName)
	if !needThumb && !needSprite {
		r.stats.Skipped.Add(1)
		return nil
	}

	if !needSprite {
		// 已有雪碧图、只需补一张缩略图：取 80% 位置一帧即可。
		pos := []float64{maxFloat(duration*0.8, 0)}
		r.setPhase("frame", 0, 1)
		thumbFrames, ferr := ExtractSourceFrames(ctx, r.cfg, src, pos, r.cfg.Width, 1, nil)
		if ferr != nil {
			recordFailure(classifyError(ferr), ferr.Error())
			return ferr
		}
		thumb := optimizeJPEG(ctx, thumbFrames[0])
		r.setPhase("upload", 0, 0)
		if err := UploadArtifact(ctx, r.cfg, task.Dir, thumbName, thumb); err != nil {
			recordFailure(classifyError(err), err.Error())
			return err
		}
		r.stats.Succeeded.Add(1)
		Failures().Remove(task.Path)
		return nil
	}

	positions := SpritePositions(duration, frames)
	// 抽帧阶段：ExtractSourceFrames 会通过 onFrame 回调上报进度。
	r.setPhase("frame", 0, len(positions))
	// 优先走 MP4 索引 / TS 窗口 / AVI(DV) 快速路径；任一步不适用都会回退逐帧远程读取。
	frameData, fast, ferr := r.extractFramesFast(ctx, task, duration, positions)
	if ferr != nil {
		log.Debugf("[videoscan] %s 快速路径失败，回退逐帧读取：%v", task.Path, ferr)
	}
	if frameData == nil {
		frameData, err = ExtractSourceFrames(ctx, r.cfg, src, positions, r.cfg.Width, r.cfg.DecodeWorkers,
			func(done, total int) { r.setPhase("frame", done, total) })
		if err != nil {
			recordFailure(classifyError(err), err.Error())
			return err
		}
	}
	// 雪碧图最后一帧（右下角）同时作为普通缩略图。
	r.setPhase("sprite", 0, 0)
	sprite, err := ComposeSpriteFromFrames(ctx, r.cfg, frameData, cols, rows)
	if err != nil {
		recordFailure(classifyError(err), err.Error())
		return err
	}
	sprite = optimizeJPEG(ctx, sprite)
	r.setPhase("upload", 0, 0)
	if needThumb {
		thumb := optimizeJPEG(ctx, frameData[len(frameData)-1])
		if err := UploadArtifact(ctx, r.cfg, task.Dir, thumbName, thumb); err != nil {
			recordFailure(classifyError(err), err.Error())
			return err
		}
	}
	if err := UploadArtifact(ctx, r.cfg, task.Dir, spriteName, sprite); err != nil {
		recordFailure(classifyError(err), err.Error())
		return err
	}
	r.stats.Succeeded.Add(1)
	Failures().Remove(task.Path)
	log.Infof("[videoscan] 完成 %s：时长 %.1fs，%dx%d，用时 %.1fs%s",
		task.Path, duration, cols, rows, time.Since(started).Seconds(), fast)
	return nil
}

// skipUnsupportedAVI 读 AVI 头判断编码是否不受支持；只需读 256KB。
func (r *scanRunner) skipUnsupportedAVI(ctx context.Context, task videoTask) (bool, string) {
	ext := strings.ToLower(path.Ext(task.Name))
	if ext != ".avi" && ext != ".divx" && ext != ".xvid" {
		return false, ""
	}
	local, err := NewLocalRange(ctx, task.Path, task.Size)
	if err != nil {
		return false, ""
	}
	defer local.Close()
	unsupported := map[string]bool{}
	for _, codec := range DefaultUnsupportedCodecs {
		unsupported[codec] = true
	}
	_, perr := prepareAVIInfo(ctx, local, local.Size(), unsupported)
	if perr == nil {
		return false, ""
	}
	if isVideoErrorReason(perr, "noframe") {
		return true, perr.Error()
	}
	return false, ""
}

// probeDuration 读取视频时长。优先用 MP4 索引（只读 moov），
// 其次是经本地代理的 ffprobe，最后才退回直接探测。
func (r *scanRunner) probeDuration(ctx context.Context, task videoTask, src FrameSource) (float64, error) {
	// 本地文件（temp 方式）直接 ffprobe 即可。
	if !src.IsRemote && src.Header == nil && strings.HasPrefix(src.Input, string(os.PathSeparator)) {
		return ProbeSourceDuration(ctx, r.cfg, src)
	}
	local, err := NewLocalRange(ctx, task.Path, task.Size)
	if err != nil {
		return ProbeSourceDuration(ctx, r.cfg, src)
	}
	defer local.Close()

	ext := strings.ToLower(path.Ext(task.Name))
	if ext == ".mp4" || ext == ".m4v" || ext == ".mov" || ext == ".qt" {
		if index, ierr := prepareMP4Index(ctx, local, local.Size()); ierr == nil && index.duration > 0 {
			return index.duration, nil
		}
	}
	// AVI 的时长写在文件头的 avih/dmlh 里，读 256KB 就能拿到，不必让 ffprobe
	// 去扫 30GB 的文件（大 AVI 上 ffprobe 会顺序读，必然超时）。
	if ext == ".avi" || ext == ".divx" || ext == ".xvid" {
		if d, derr := probeAVIDuration(ctx, local, local.Size()); derr == nil && d > 0 {
			return d, nil
		}
	}
	proxyURL, release, perr := OpenProxyURL(ctx, task.Path, task.Size)
	if perr != nil {
		return ProbeSourceDuration(ctx, r.cfg, src)
	}
	defer release()
	return ProbeSourceDuration(ctx, r.cfg, FrameSource{Input: proxyURL})
}

// extractFramesFast 按容器类型尝试快速路径。返回 (帧, 日志后缀, 错误)。
// 不适用的格式返回 errFastPathUnavailable，调用方据此回退。
func (r *scanRunner) extractFramesFast(ctx context.Context, task videoTask, duration float64, positions []float64) ([][]byte, string, error) {
	// 快速路径需要随机读取能力，只有 proxy 方式具备（remote 直链和 temp 也能，
	// 但 temp 已完整下载，直接本地逐帧抽更快，没必要再走窗口逻辑）。
	if r.cfg.ScanReadMode == ReadModeTemp {
		return nil, "", nil
	}
	local, err := NewLocalRange(ctx, task.Path, task.Size)
	if err != nil {
		return nil, "", err
	}
	defer local.Close()

	ext := strings.ToLower(path.Ext(task.Name))
	switch ext {
	case ".mp4", ".m4v", ".mov", ".qt", ".m4s", ".f4v", ".mkv", ".webm", ".mk3d":
		// MKV/WebM 也常是 MP4 风格索引，先按 MP4 试；失败自然回退。
		index, ierr := prepareMP4Index(ctx, local, local.Size())
		if ierr == nil {
			frames, xerr := index.extractSpriteFrames(ctx, r.cfg, local, positions, r.cfg.Width, r.cfg.DecodeWorkers)
			if xerr == nil {
				return frames, "（MP4 索引）", nil
			}
			if ctx.Err() != nil {
				return nil, "", ctx.Err()
			}
			return nil, "", xerr
		}
		return nil, "", ierr
	case ".ts", ".m2ts", ".mts", ".m2t":
		packet, derr := detectTSPacket(ctx, local, local.Size())
		if derr != nil {
			return nil, "", derr
		}
		if packet == 0 {
			return nil, "", fastPathUnavailable("不是 TS")
		}
		frames, xerr := extractTSFrames(ctx, r.cfg, local, local.Size(), duration, positions, packet, r.cfg.Width)
		if xerr == nil {
			return frames, "（TS 窗口）", nil
		}
		return nil, "", xerr
	case ".avi", ".divx", ".xvid":
		unsupported := map[string]bool{}
		for _, codec := range DefaultUnsupportedCodecs {
			unsupported[codec] = true
		}
		info, perr := prepareAVIInfo(ctx, local, local.Size(), unsupported)
		if perr != nil {
			return nil, "", perr
		}
		frames, xerr := extractDVFrames(ctx, r.cfg, local, local.Size(), duration, positions, info, r.cfg.Width)
		if xerr == nil {
			return frames, "（AVI DV）", nil
		}
		return nil, "", xerr
	}
	return nil, "", fastPathUnavailable("不支持的容器")
}

// openSource 按读取方式打开视频源；返回可直接交给 ffmpeg 的 FrameSource。
func (r *scanRunner) openSource(ctx context.Context, task videoTask) (FrameSource, func(), error) {
	switch r.cfg.ScanReadMode {
	case ReadModeRemote:
		u, header, release, err := OpenRemoteURL(ctx, task.Path)
		if err != nil {
			return FrameSource{}, nil, err
		}
		// 直链方式只在服务端能按 Range 读取时才有优势。部分存储（例如 115 CDN）
		// 对未知 UA/请求方式会退化成整文件 GET，此时本地代理更稳，因此返回的
		// FrameSource 会记录直链信息，由调用方在失败时回退。
		return FrameSource{Input: u, Header: header, IsRemote: true, Fallback: task.Path, FallbackSize: task.Size}, release, nil
	case ReadModeTemp:
		p, release, err := DownloadTemp(ctx, task.Path, task.Size, func(done, total int64) {
			if total > 0 && done == total {
				r.stats.BytesIn.Add(done)
			}
		})
		if err != nil {
			return FrameSource{}, nil, err
		}
		return FrameSource{Input: p}, release, nil
	default:
		u, release, err := OpenProxyURL(ctx, task.Path, task.Size)
		if err != nil {
			return FrameSource{}, nil, err
		}
		return FrameSource{Input: u}, release, nil
	}
}

// classifyError 把错误映射成与脚本一致的失败原因，方便记录。
func classifyError(err error) string {
	var ve *VideoError
	if asVideoError(err, &ve) {
		return ve.Reason
	}
	return classifyFFmpegError(err.Error())
}

func asVideoError(err error, target **VideoError) bool {
	for err != nil {
		if ve, ok := err.(*VideoError); ok {
			*target = ve
			return true
		}
		u, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

// IsThrottleError 判断错误是否属于上游限流（403/429/5xx、WAF 拦截等），
// 这类错误应当整任务暂停，而不是继续把后面的视频一个个撞上去。
func IsThrottleError(err error) bool {
	var ve *VideoError
	if asVideoError(err, &ve) {
		switch ve.Reason {
		case "ratelimited", "server", "auth", "forbidden":
			return true
		}
	}
	lower := strings.ToLower(err.Error())
	for _, marker := range []string{
		"403", "429", "too many requests", "rate limit", "ratelimit",
		"status code: 5", "502", "503", "504", "waf", "forbidden",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// reportThrottle 在遇到限流时暂停任务。
// 配置了重试分钟数时自动等待后继续；否则一直暂停，直到用 ResumeScan 手动继续。
func (r *scanRunner) reportThrottle(ctx context.Context, err error) {
	r.throttled.Add(1)
	r.pauseMu.Lock()
	if r.paused {
		r.pauseMu.Unlock()
		return
	}
	r.paused = true
	r.pauseReason = err.Error()
	minutes := r.opts.ThrottleRetryMinutes
	if minutes > 0 {
		r.pausedUntil = time.Now().Add(time.Duration(minutes * float64(time.Minute)))
	} else {
		r.pausedUntil = time.Time{}
	}
	r.pauseMu.Unlock()

	if minutes > 0 {
		log.Warnf("[videoscan] 检测到上游限流，暂停 %.0f 分钟后自动重试：%v", minutes, err)
	} else {
		log.Warnf("[videoscan] 检测到上游限流，任务已暂停（等待手动继续）：%v", err)
	}
	go r.waitResume(ctx)
}

// waitResume 在暂停被解除后清除暂停状态。
func (r *scanRunner) waitResume(ctx context.Context) {
	r.pauseMu.Lock()
	until := r.pausedUntil
	r.pauseMu.Unlock()

	if !until.IsZero() {
		timer := time.NewTimer(time.Until(until))
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		case <-r.resumeCh:
		}
	} else {
		select {
		case <-ctx.Done():
			return
		case <-r.resumeCh:
		}
	}

	r.pauseMu.Lock()
	r.paused = false
	r.pausedUntil = time.Time{}
	r.pauseReason = ""
	r.pauseMu.Unlock()
	log.Infof("[videoscan] 已解除暂停，继续刮削")
}

// ResumeScan 手动继续被限流暂停的任务，并同步把暂停状态里已成功的计数保留。
func (r *scanRunner) ResumeScan() bool {
	r.pauseMu.Lock()
	paused := r.paused
	r.pauseMu.Unlock()
	if !paused {
		return false
	}
	select {
	case r.resumeCh <- struct{}{}:
	default:
	}
	return true
}

// ResumeScan 手动继续当前任务的刮削。
func ResumeScan() bool {
	currentRunnerMu.Lock()
	runner := currentRunner
	currentRunnerMu.Unlock()
	if runner == nil {
		return false
	}
	return runner.ResumeScan()
}

// waitWhilePaused 在主循环里阻塞，直到暂停解除或任务取消。
func (r *scanRunner) waitWhilePaused(ctx context.Context) bool {
	for {
		r.pauseMu.Lock()
		paused := r.paused
		r.pauseMu.Unlock()
		if !paused {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(time.Second):
		}
	}
}
