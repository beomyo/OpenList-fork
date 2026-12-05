import { r } from "~/utils"
import type { Resp } from "~/types"

export interface VideoScanState {
  running: boolean
  root?: string
  cache_root?: string
  read_mode?: string
  workers?: number
  decode_workers?: number
  folders_scanned?: number
  videos_found?: number
  pending?: number
  succeeded?: number
  skipped?: number
  failed?: number
  current?: string
  started_at?: string
  elapsed_seconds?: number
  finished?: boolean
  canceled?: boolean
  error?: string
  paused?: boolean
  paused_until?: string
  paused_reason?: string
  throttled?: number
  throttle_retry_minutes?: number
  /** 队列细节（Fork 页实时进度） */
  queued?: number
  active?: number
  total_tasks?: number
  bytes_in?: number
  processed?: number
  rate?: number
  compress?: boolean
  current_phase?: string
  eta_seconds?: number
  current_stage?: string
  current_frame?: number
  current_frames?: number
}

export interface VideoScanFailure {
  path: string
  reason: string
  message: string
  timestamp: string
}

export interface VideoScanStartReq {
  path: string
  cache_root?: string
  read_mode?: string
  workers?: number
  decode_workers?: number
  rate?: number
  retry_failed?: boolean
  compress?: boolean
  /** 限流后等待多少分钟自动重试；0 表示暂停等待手动继续 */
  throttle_retry_minutes?: number
}

/** 读取刮削任务状态 */
export const getVideoScanState = () =>
  r.get("/admin/video_scan/state") as Promise<Resp<VideoScanState>>

/** 启动文件夹刮削 */
export const startVideoScan = (req: VideoScanStartReq) =>
  r.post("/admin/video_scan/start", req) as Promise<Resp<VideoScanState>>

/** 停止刮削 */
export const stopVideoScan = () =>
  r.post("/admin/video_scan/stop", null) as Promise<Resp<null>>

/** 继续被限流暂停的任务 */
export const resumeVideoScan = () =>
  r.post("/admin/video_scan/resume", null) as Promise<Resp<null>>

/** 失败清单 */
export const getVideoScanFailures = () =>
  r.get("/admin/video_scan/failures") as Promise<
    Resp<{ content: VideoScanFailure[]; total: number }>
  >

/** 清空失败清单 */
export const clearVideoScanFailures = () =>
  r.post("/admin/video_scan/failures/clear", null) as Promise<
    Resp<{ cleared: number }>
  >
