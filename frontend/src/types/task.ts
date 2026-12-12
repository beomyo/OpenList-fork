export interface TaskInfo {
  id: string
  name: string
  creator: string
  creator_role: number
  state: number
  status: string
  progress: number
  start_time: string | null
  end_time: string | null
  total_bytes: number
  error: string
  /** 当前传输速度（字节/秒），后端实时计算 */
  speed: number
  /** 本次运行已传输的字节数 */
  done_bytes: number
  /** 任务被跳过（例如复制排重命中）而不是真正完成 */
  skipped: boolean
}
