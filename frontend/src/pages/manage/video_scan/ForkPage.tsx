import {
  Alert,
  AlertDescription,
  AlertIcon,
  Badge,
  Box,
  Button,
  Center,
  Divider,
  FormControl,
  FormLabel,
  HStack,
  Heading,
  Input,
  Modal,
  ModalBody,
  ModalCloseButton,
  ModalContent,
  ModalFooter,
  ModalHeader,
  ModalOverlay,
  Progress,
  Select,
  SelectContent,
  SelectIcon,
  SelectListbox,
  SelectOption,
  SelectOptionIndicator,
  SelectOptionText,
  SelectTrigger,
  SelectValue,
  Spinner,
  Switch,
  Tab,
  TabList,
  TabPanel,
  Table,
  Tabs,
  Tbody,
  Td,
  Text,
  Th,
  Thead,
  Tr,
  VStack,
  createDisclosure,
} from "@hope-ui/solid"
import { For, Show, createMemo, createSignal, onCleanup, onMount } from "solid-js"
import { TbFolder, TbPlayerStop, TbRefresh, TbTerminal2 } from "solid-icons/tb"
import CommonSettings from "../settings/Common"
import { EnhancedFolderTree } from "~/components"
import { useT } from "~/hooks"
import { Group, type SettingItem } from "~/types"
import { fsMkdir, notify, handleResp, r } from "~/utils"
import {
  clearVideoScanFailures,
  getVideoScanFailures,
  getVideoScanState,
  resumeVideoScan,
  startVideoScan,
  stopVideoScan,
  type VideoScanFailure,
  type VideoScanState,
} from "~/utils/video_scan_api"

/** 「视频缩略图」分组里的设置项（从设置页整体移到这里） */
const THUMB_KEYS_BASIC = [
  "video_thumb_enabled",
  "video_thumb_ffmpeg_path",
  "video_thumb_ffprobe_path",
  "video_thumb_caesium_path",
]
const THUMB_KEYS_LIMITS = [
  "video_thumb_ffmpeg_workers",
  "video_thumb_rate_115",
  "video_thumb_retries",
  "video_thumb_pending_retries",
  "video_scan_scan_rate",
  "video_scan_min_video_seconds",
  "video_scan_retry_failed",
  "video_scan_throttle_minutes",
]

const READ_MODES = [
  { value: "proxy", label: "manage.video_scan.mode_proxy" },
  { value: "remote", label: "manage.video_scan.mode_remote" },
  { value: "temp", label: "manage.video_scan.mode_temp" },
]

interface LogEntry {
  time: string
  level: string
  message: string
}

interface RecentLogsResp {
  enabled: boolean
  content: LogEntry[]
  total: number
}

const LOG_LEVELS = [
  { value: "", label: "all" },
  { value: "info", label: "info" },
  { value: "warning", label: "warn" },
  { value: "error", label: "error" },
]

const LOG_LIMITS = [100, 200, 300, 500]

/** 把秒数格式化成 1h 2m 3s / 2m 3s / 3s。 */
const fmtDuration = (seconds: number | undefined): string => {
  const s = Math.max(0, Math.floor(seconds ?? 0))
  if (s === 0) return "0s"
  const h = Math.floor(s / 3600)
  const m = Math.floor((s % 3600) / 60)
  const rest = s % 60
  if (h > 0) return `${h}h ${m}m`
  if (m > 0) return `${m}m ${rest}s`
  return `${rest}s`
}

const fmtBytes = (bytes: number | undefined): string => {
  const b = bytes ?? 0
  if (b <= 0) return "-"
  const units = ["B", "KiB", "MiB", "GiB", "TiB"]
  let v = b
  let i = 0
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024
    i++
  }
  return `${v.toFixed(v >= 100 || i === 0 ? 0 : 1)} ${units[i]}`
}

const levelScheme = (level: string) => {
  switch (level.toLowerCase()) {
    case "error":
    case "fatal":
    case "panic":
      return "danger"
    case "warning":
    case "warn":
      return "warning"
    default:
      return "neutral"
  }
}

/** 一个小号的指标块。 */
const StatTile = (props: {
  label: string
  value: string
  hint?: string
  accent?: string
}) => (
  <Box
    flex="1 1 120px"
    minW="110px"
    px="$3"
    py="$2"
    rounded="$md"
    bgColor="$neutral2"
    border="1px solid $neutral4"
  >
    <Text fontSize="$xs" color="$neutral11" mb="2px">
      {props.label}
    </Text>
    <Text fontWeight="$semibold" color={props.accent ?? "$neutral12"}>
      {props.value}
    </Text>
    <Show when={props.hint}>
      <Text fontSize="$xs" color="$neutral11">
        {props.hint}
      </Text>
    </Show>
  </Box>
)

/**
 * Fork 功能页：本分支额外提供、上游 OpenList 没有的能力集中在这里，
 * 与原版功能隔离。目前包含视频缩略图刮削、运行日志与相关高级设置。
 */
const ForkPage = () => {
  const t = useT()
  const [state, setState] = createSignal<VideoScanState | null>(null)
  const [failures, setFailures] = createSignal<VideoScanFailure[]>([])
  const [path, setPath] = createSignal("")
  const [cacheRoot, setCacheRoot] = createSignal("")
  const [readMode, setReadMode] = createSignal("proxy")
  const [workers, setWorkers] = createSignal(1)
  const [decodeWorkers, setDecodeWorkers] = createSignal(1)
  const [rate, setRate] = createSignal(1)
  const [retryFailed, setRetryFailed] = createSignal(false)
  const [compress, setCompress] = createSignal(true)
  const [throttleMode, setThrottleMode] = createSignal<"retry" | "pause">("retry")
  const [throttleMinutes, setThrottleMinutes] = createSignal(30)
  const [resuming, setResuming] = createSignal(false)
  const [starting, setStarting] = createSignal(false)
  const [stopping, setStopping] = createSignal(false)
  const [clearing, setClearing] = createSignal(false)
  const [tab, setTab] = createSignal(0)

  // 日志
  const [logs, setLogs] = createSignal<LogEntry[]>([])
  const [logsEnabled, setLogsEnabled] = createSignal(true)
  const [logsLoading, setLogsLoading] = createSignal(false)
  const [logLevel, setLogLevel] = createSignal("")
  const [logLimit, setLogLimit] = createSignal(200)
  const [logAuto, setLogAuto] = createSignal(true)

  const tree = createDisclosure()

  // 任务参数默认值来自后台「视频缩略图」设置，页面上修改只在本次任务生效；
  // 想长期保存就去下方「设置」区域修改。
  const loadDefaults = async () => {
    const resp = (await r.get(`/admin/setting/list?group=${Group.VIDEO_THUMB}`)) as {
      code: number
      data?: SettingItem[]
    }
    if (resp.code !== 200 || !resp.data) return
    const get = (key: string) => resp.data?.find((i) => i.key === key)?.value
    if (get("video_thumb_cache_root")) setCacheRoot(get("video_thumb_cache_root")!)
    if (get("video_thumb_image_workers"))
      setWorkers(Number(get("video_thumb_image_workers")) || 1)
    if (get("video_thumb_decode_workers"))
      setDecodeWorkers(Number(get("video_thumb_decode_workers")) || 1)
    if (get("video_scan_read_mode")) setReadMode(get("video_scan_read_mode")!)
    if (get("video_scan_retry_failed"))
      setRetryFailed(get("video_scan_retry_failed") === "true")
    // 扫描限速按「每个视频至少处理多少秒」换算成「每秒处理视频数」。
    const minSecs = Number(get("video_scan_min_video_seconds") || "4")
    if (minSecs > 0) setRate(Math.round((1 / minSecs) * 100) / 100)
  }

  const loadState = async () => {
    const resp = await getVideoScanState()
    if (resp.code === 200 && resp.data) setState(resp.data)
  }

  const loadFailures = async () => {
    const resp = await getVideoScanFailures()
    if (resp.code === 200 && resp.data) setFailures(resp.data.content || [])
  }

  // 任务结束的那一刻再拉一次状态与失败清单，避免最后一次失败被轮询漏掉。
  let wasRunning = false
  const refreshOnFinish = async () => {
    const s = state()
    const runningNow = s?.running === true
    if (wasRunning && !runningNow) {
      await Promise.all([loadState(), loadFailures()])
    }
    wasRunning = runningNow
  }

  const loadLogs = async (silent = false) => {
    if (!silent) setLogsLoading(true)
    const params = new URLSearchParams({ limit: String(logLimit()) })
    if (logLevel()) params.set("level", logLevel())
    const resp = (await r.get(
      `/admin/logs/recent?${params.toString()}`,
    )) as { code: number; data?: RecentLogsResp; message?: string }
    if (!silent) setLogsLoading(false)
    if (resp.code === 200 && resp.data) {
      setLogsEnabled(resp.data.enabled)
      setLogs(resp.data.content || [])
    } else if (!silent) {
      notify.error(resp.message || t("manage.video_scan.log_load_failed"))
    }
  }

  // 状态轮询：运行中 1.5s，空闲 5s，减少不必要的请求。
  let stateTimer: number | undefined
  const scheduleState = () => {
    stateTimer = window.setTimeout(
      async () => {
        await loadState()
        // 运行期间也刷新失败清单，失败视频能即时出现，不用等任务结束。
        if (state()?.running) await loadFailures()
        refreshOnFinish()
        scheduleState()
      },
      state()?.running ? 1500 : 5000,
    )
  }

  let logTimer: number | undefined
  const scheduleLogs = () => {
    logTimer = window.setTimeout(
      async () => {
        if (logAuto() && tab() === 1) await loadLogs(true)
        scheduleLogs()
      },
      3000,
    )
  }

  onMount(async () => {
    await Promise.all([loadState(), loadFailures(), loadDefaults()])
    scheduleState()
    loadLogs()
    scheduleLogs()
  })
  onCleanup(() => {
    if (stateTimer) window.clearTimeout(stateTimer)
    if (logTimer) window.clearTimeout(logTimer)
  })

  const running = () => state()?.running === true

  const start = async () => {
    if (!path()) {
      notify.error(t("manage.video_scan.choose_folder_first"))
      return
    }
    setStarting(true)
    const resp = await startVideoScan({
      path: path(),
      cache_root: cacheRoot(),
      read_mode: readMode(),
      workers: workers(),
      decode_workers: decodeWorkers(),
      rate: rate(),
      retry_failed: retryFailed(),
      compress: compress(),
      throttle_retry_minutes:
        throttleMode() === "retry" ? throttleMinutes() : 0,
    })
    setStarting(false)
    if (resp.code === 200) {
      notify.success(t("manage.video_scan.started"))
      if (resp.data) setState(resp.data)
    } else {
      notify.error(resp.message || t("manage.video_scan.start_failed"))
    }
  }

  const resume = async () => {
    setResuming(true)
    const resp = await resumeVideoScan()
    setResuming(false)
    if (resp.code === 200) notify.success(t("manage.video_scan.resumed"))
    else notify.error(resp.message || t("manage.video_scan.resume_failed"))
  }

  const stop = async () => {
    setStopping(true)
    const resp = await stopVideoScan()
    setStopping(false)
    if (resp.code === 200) notify.success(t("manage.video_scan.stopping"))
    else notify.error(resp.message || t("manage.video_scan.stop_failed"))
  }

  const clearFailures = async () => {
    setClearing(true)
    const resp = await clearVideoScanFailures()
    setClearing(false)
    if (resp.code === 200) {
      notify.success(
        t("manage.video_scan.failures_cleared", {
          count: resp.data?.cleared ?? 0,
        }),
      )
      loadFailures()
    } else {
      notify.error(resp.message)
    }
  }

  const makeCacheRoot = async () => {
    const root = cacheRoot().trim()
    if (!root) return
    const resp = await fsMkdir(root)
    handleResp(resp, () => {
      notify.success(t("manage.video_scan.cache_root_created"))
    })
  }

  /** 总进度：扫描阶段只能显示「发现视频」的不确定进度；处理阶段按总数算。 */
  const progressPercent = () => {
    const s = state()
    if (!s) return 0
    const total = s.total_tasks ?? 0
    if (total > 0) {
      const done = s.processed ?? 0
      return Math.min(100, Math.round((done / total) * 100))
    }
    // 扫描阶段：用已扫描目录数做缓慢爬升的假进度，避免一直停在 0。
    const folders = s.folders_scanned ?? 0
    if (s.running && folders > 0) {
      return Math.min(40, Math.round((folders / (folders + 12)) * 100))
    }
    return s.finished ? 100 : 0
  }

  const statusText = () => {
    const s = state()
    if (!s) return t("manage.video_scan.status_idle")
    if (stopping()) return t("manage.video_scan.status_stopping")
    if (s.paused) return t("manage.video_scan.status_paused")
    if (s.running)
      return s.current_phase === "processing"
        ? t("manage.video_scan.status_processing")
        : t("manage.video_scan.status_scanning")
    if (s.error) return t("manage.video_scan.status_failed")
    if (s.canceled) return t("manage.video_scan.status_canceled")
    if (s.finished) return t("manage.video_scan.status_done")
    return t("manage.video_scan.status_idle")
  }

  const statusColor = () => {
    const s = state()
    if (!s) return "neutral"
    if (s.paused) return "warning"
    if (s.running) return "info"
    if (s.error) return "danger"
    if (s.finished && !s.canceled) return "success"
    return "neutral"
  }

  const statCards = createMemo(() => {
    const s = state()
    return [
      {
        label: t("manage.video_scan.folders"),
        value: String(s?.folders_scanned ?? 0),
      },
      {
        label: t("manage.video_scan.videos"),
        value: String(s?.videos_found ?? 0),
      },
      {
        label: t("manage.video_scan.succeeded"),
        value: String(s?.succeeded ?? 0),
        accent: "$success11",
      },
      {
        label: t("manage.video_scan.skipped"),
        value: String(s?.skipped ?? 0),
      },
      {
        label: t("manage.video_scan.failed"),
        value: String(s?.failed ?? 0),
        accent: (s?.failed ?? 0) > 0 ? "$danger11" : undefined,
      },
      {
        label: t("manage.video_scan.elapsed"),
        value: fmtDuration(s?.elapsed_seconds),
      },
    ]
  })

  const pipelineStages = createMemo(() => {
    const s = state()
    const running = s?.running === true
    const stage =
      s?.current_phase === "scanning" ? "scan" : (s?.current_stage ?? "")
    const order = ["scan", "read", "frame", "sprite", "upload"]
    const currentIdx = order.indexOf(stage)
    return [
      { label: t("manage.video_scan.flow_scan") },
      { label: t("manage.video_scan.flow_read") },
      { label: t("manage.video_scan.flow_frame") },
      { label: t("manage.video_scan.flow_sprite") },
      { label: t("manage.video_scan.flow_upload") },
    ].map((stage, idx) => ({
      ...stage,
      active: running && idx === currentIdx,
      done: running && currentIdx >= 0 && idx < currentIdx,
    }))
  })

  return (
    <VStack
      w="$full"
      alignItems="stretch"
      spacing="$4"
      p={{ "@initial": "$3", "@md": "$6" }}
      maxW="1400px"
    >
      <VStack alignItems="flex-start" spacing="2px">
        <Heading size="lg">{t("manage.video_scan.title")}</Heading>
        <Text fontSize="$sm" color="$neutral11">
          {t("manage.video_scan.desc")}
        </Text>
      </VStack>

      <Tabs index={tab()} onChange={setTab}>
        <TabList>
          <Tab>{t("manage.video_scan.tabs_scan")}</Tab>
          <Tab>{t("manage.video_scan.tabs_logs")}</Tab>
          <Tab>{t("manage.video_scan.tabs_settings")}</Tab>
        </TabList>

        {/* ---------------- 缩略图刮削 ---------------- */}
        <TabPanel>
          <VStack pt="$4" spacing="$4" alignItems="stretch">
            {/* 任务参数与操作 */}
            <Box bgColor="$neutral1" rounded="$lg" border="1px solid $neutral4">
              <HStack
                px="$4"
                py="$3"
                borderBottom="1px solid $neutral4"
                justifyContent="space-between"
              >
                <Heading size="sm">
                  {t("manage.video_scan.task_title")}
                </Heading>
                <Badge colorScheme={statusColor()}>{statusText()}</Badge>
              </HStack>
              <VStack spacing="$4" alignItems="stretch" p="$4">
                <FormControl>
                  <FormLabel>{t("manage.video_scan.source_folder")}</FormLabel>
                  <HStack spacing="$2">
                    <Input
                      flex="1"
                      placeholder="/115/Movies"
                      value={path()}
                      readOnly
                    />
                    <Button
                      colorScheme="accent"
                      leftIcon={<TbFolder />}
                      onClick={tree.onOpen}
                      disabled={running()}
                    >
                      {t("manage.video_scan.choose_folder")}
                    </Button>
                  </HStack>
                  <Text fontSize="$xs" color="$neutral11">
                    {t("manage.video_scan.source_folder_tips")}
                  </Text>
                </FormControl>

                <HStack spacing="$4" flexWrap="wrap" alignItems="flex-start">
                  <FormControl w="220px">
                    <FormLabel>{t("manage.video_scan.cache_root")}</FormLabel>
                    <HStack spacing="$2">
                      <Input
                        flex="1"
                        placeholder="/UC/cache"
                        value={cacheRoot()}
                        onInput={(e) => setCacheRoot(e.currentTarget.value)}
                      />
                      <Button variant="ghost" onClick={makeCacheRoot}>
                        {t("manage.video_scan.create_folder")}
                      </Button>
                    </HStack>
                  </FormControl>
                  <FormControl w="220px">
                    <FormLabel>{t("manage.video_scan.read_mode")}</FormLabel>
                    <Select
                      value={readMode()}
                      onChange={(v) => setReadMode(v)}
                    >
                      <SelectTrigger>
                        <SelectValue />
                        <SelectIcon />
                      </SelectTrigger>
                      <SelectContent>
                        <SelectListbox>
                          <For each={READ_MODES}>
                            {(m) => (
                              <SelectOption value={m.value}>
                                <SelectOptionText>
                                  {t(m.label)}
                                </SelectOptionText>
                                <SelectOptionIndicator />
                              </SelectOption>
                            )}
                          </For>
                        </SelectListbox>
                      </SelectContent>
                    </Select>
                  </FormControl>
                  <FormControl w="150px">
                    <FormLabel>{t("manage.video_scan.workers")}</FormLabel>
                    <Input
                      type="number"
                      value={workers()}
                      onInput={(e) =>
                        setWorkers(Number(e.currentTarget.value) || 1)
                      }
                    />
                  </FormControl>
                  <FormControl w="150px">
                    <FormLabel>
                      {t("manage.video_scan.decode_workers")}
                    </FormLabel>
                    <Input
                      type="number"
                      value={decodeWorkers()}
                      onInput={(e) =>
                        setDecodeWorkers(Number(e.currentTarget.value) || 1)
                      }
                    />
                  </FormControl>
                  <FormControl w="150px">
                    <FormLabel>{t("manage.video_scan.rate")}</FormLabel>
                    <Input
                      type="number"
                      step="0.1"
                      value={rate()}
                      onInput={(e) =>
                        setRate(Number(e.currentTarget.value) || 0)
                      }
                    />
                  </FormControl>
                </HStack>

                <HStack spacing="$6" flexWrap="wrap">
                  <FormControl
                    display="flex"
                    alignItems="center"
                    gap="$2"
                    w="auto"
                  >
                    <FormLabel m="0">
                      {t("manage.video_scan.retry_failed")}
                    </FormLabel>
                    <Switch
                      checked={retryFailed()}
                      onChange={(e) =>
                        setRetryFailed(e.currentTarget.checked)
                      }
                    />
                  </FormControl>
                  <FormControl
                    display="flex"
                    alignItems="center"
                    gap="$2"
                    w="auto"
                  >
                    <FormLabel m="0">
                      {t("manage.video_scan.compress")}
                    </FormLabel>
                    <Switch
                      checked={compress()}
                      onChange={(e) => setCompress(e.currentTarget.checked)}
                    />
                  </FormControl>
                  <FormControl
                    display="flex"
                    alignItems="center"
                    gap="$2"
                    w="auto"
                  >
                    <FormLabel m="0">
                      {t("manage.video_scan.throttle_policy")}
                    </FormLabel>
                    <Box w="200px">
                      <Select
                        value={throttleMode()}
                        onChange={(v) =>
                          setThrottleMode(v as "retry" | "pause")
                        }
                      >
                        <SelectTrigger>
                          <SelectValue />
                          <SelectIcon />
                        </SelectTrigger>
                        <SelectContent>
                          <SelectListbox>
                            <SelectOption value="retry">
                              <SelectOptionText>
                                {t("manage.video_scan.throttle_retry")}
                              </SelectOptionText>
                              <SelectOptionIndicator />
                            </SelectOption>
                            <SelectOption value="pause">
                              <SelectOptionText>
                                {t("manage.video_scan.throttle_pause")}
                              </SelectOptionText>
                              <SelectOptionIndicator />
                            </SelectOption>
                          </SelectListbox>
                        </SelectContent>
                      </Select>
                    </Box>
                    <Show when={throttleMode() === "retry"}>
                      <Input
                        w="80px"
                        type="number"
                        value={throttleMinutes()}
                        onInput={(e) =>
                          setThrottleMinutes(Number(e.currentTarget.value) || 0)
                        }
                      />
                      <Text fontSize="$sm">
                        {t("manage.video_scan.throttle_minutes_unit")}
                      </Text>
                    </Show>
                  </FormControl>
                </HStack>

                <HStack spacing="$2">
                  <Button
                    colorScheme="accent"
                    loading={starting()}
                    disabled={running()}
                    onClick={start}
                  >
                    {t("manage.video_scan.start")}
                  </Button>
                  <Button
                    variant="subtle"
                    colorScheme="danger"
                    leftIcon={<TbPlayerStop />}
                    loading={stopping()}
                    disabled={!running()}
                    onClick={stop}
                  >
                    {t("manage.video_scan.stop")}
                  </Button>
                </HStack>
              </VStack>
            </Box>

            {/* 进度 */}
            <Box bgColor="$neutral1" rounded="$lg" border="1px solid $neutral4">
              <HStack
                px="$4"
                py="$3"
                borderBottom="1px solid $neutral4"
                justifyContent="space-between"
              >
                <Heading size="sm">
                  {t("manage.video_scan.progress_title")}
                </Heading>
                <Text fontSize="$sm" color="$neutral11">
                  {t("manage.video_scan.elapsed_hint", {
                    time: fmtDuration(state()?.elapsed_seconds),
                  })}
                </Text>
              </HStack>
              <VStack spacing="$3" alignItems="stretch" p="$4">
                <Show
                  when={state()}
                  fallback={
                    <Text fontSize="$sm" color="$neutral11">
                      {t("manage.video_scan.no_task")}
                    </Text>
                  }
                >
                  <Show when={state()?.paused}>
                    <Alert status="warning" variant="subtle">
                      <AlertIcon />
                      <AlertDescription>
                        <HStack
                          spacing="$3"
                          alignItems="center"
                          flexWrap="wrap"
                        >
                          <Text fontSize="$sm">
                            {state()?.paused_until
                              ? t("manage.video_scan.paused_until", {
                                  time: state()?.paused_until ?? "",
                                })
                              : t("manage.video_scan.paused_manual")}
                          </Text>
                          <Button
                            size="xs"
                            loading={resuming()}
                            onClick={resume}
                          >
                            {t("manage.video_scan.resume")}
                          </Button>
                        </HStack>
                        <Text fontSize="$xs" color="$neutral11">
                          {state()?.paused_reason}
                        </Text>
                      </AlertDescription>
                    </Alert>
                  </Show>

                  <Show when={(state()?.error ?? "") !== ""}>
                    <Alert status="danger" variant="subtle">
                      <AlertIcon />
                      <AlertDescription>{state()?.error}</AlertDescription>
                    </Alert>
                  </Show>

                  <Box>
                    <HStack justifyContent="space-between" mb="$1">
                      <Text fontSize="$sm" fontWeight="$semibold">
                        {t("manage.video_scan.progress_overall")}
                      </Text>
                      <Text fontSize="$sm" color="$neutral11">
                        {progressPercent()}%
                        <Show when={(state()?.total_tasks ?? 0) > 0}>
                          {" · "}
                          {t("manage.video_scan.progress_detail", {
                            done: String(state()?.processed ?? 0),
                            total: String(state()?.total_tasks ?? 0),
                          })}
                        </Show>
                      </Text>
                    </HStack>
                    <Progress value={progressPercent()} />
                  </Box>

                  <HStack spacing="$2" flexWrap="wrap">
                    <StatTile
                      label={t("manage.video_scan.total_tasks")}
                      value={String(state()?.total_tasks ?? 0)}
                      hint={t("manage.video_scan.concurrency_hint", {
                        workers: String(state()?.workers ?? 0),
                        decode: String(state()?.decode_workers ?? 0),
                      })}
                    />
                    <StatTile
                      label={t("manage.video_scan.active")}
                      value={String(state()?.active ?? 0)}
                      accent={
                        (state()?.active ?? 0) > 0 ? "$info11" : undefined
                      }
                    />
                    <StatTile
                      label={t("manage.video_scan.queued")}
                      value={String(state()?.queued ?? 0)}
                    />
                    <StatTile
                      label={t("manage.video_scan.rate")}
                      value={`${(state()?.rate ?? 0).toFixed(2)}/s`}
                      hint={t("manage.video_scan.per_video")}
                    />
                    <StatTile
                      label={t("manage.video_scan.eta")}
                      value={
                        (state()?.eta_seconds ?? 0) > 0
                          ? t("manage.video_scan.eta_hint_value", {
                              time: fmtDuration(state()?.eta_seconds),
                            })
                          : "-"
                      }
                    />
                    <Show when={state()?.read_mode === "temp"}>
                      <StatTile
                        label={t("manage.video_scan.bytes_in")}
                        value={fmtBytes(state()?.bytes_in)}
                      />
                    </Show>
                  </HStack>

                  <HStack spacing="$2" flexWrap="wrap">
                    <For each={statCards()}>
                      {(card) => (
                        <StatTile
                          label={card.label}
                          value={card.value}
                          accent={card.accent}
                        />
                      )}
                    </For>
                  </HStack>

                  <Divider />

                  <Box>
                    <Text fontSize="$sm" fontWeight="$semibold" mb="$2">
                      {t("manage.video_scan.current")}
                    </Text>
                    <Text
                      fontSize="$sm"
                      color="$neutral11"
                      css={{ wordBreak: "break-all" }}
                    >
                      {state()?.current || "-"}
                    </Text>
                    <Show
                      when={
                        (state()?.current_frames ?? 0) > 0 &&
                        state()?.current_stage === "frame"
                      }
                    >
                      <HStack spacing="$2" mt="$2" alignItems="center">
                        <Text fontSize="$xs" color="$neutral11">
                          {t("manage.video_scan.frame_progress", {
                            done: String(state()?.current_frame ?? 0),
                            total: String(state()?.current_frames ?? 0),
                          })}
                        </Text>
                        <Box flex="1" maxW="240px">
                          <Progress
                            size="xs"
                            value={Math.round(
                              ((state()?.current_frame ?? 0) /
                                (state()?.current_frames || 1)) *
                                100,
                            )}
                          />
                        </Box>
                      </HStack>
                    </Show>
                  </Box>

                  <HStack spacing="$2" flexWrap="wrap">
                    <For each={pipelineStages()}>
                      {(stage, index) => (
                        <HStack
                          spacing="$1"
                          px="$2.5"
                          py="$1"
                          rounded="$full"
                          bgColor={
                            stage.active
                              ? "$info4"
                              : stage.done
                                ? "$success3"
                                : "$neutral2"
                          }
                        >
                          <Text
                            fontSize="$xs"
                            fontWeight={stage.active ? "$semibold" : "$normal"}
                            color={
                              stage.active
                                ? "$info11"
                                : stage.done
                                  ? "$success11"
                                  : "$neutral11"
                            }
                          >
                            {index() + 1}. {stage.label}
                          </Text>
                        </HStack>
                      )}
                    </For>
                  </HStack>

                  <Text fontSize="$xs" color="$neutral11">
                    {t("manage.video_scan.mode_label")}:{" "}
                    {state()?.read_mode || "-"}
                    {" · "}
                    {t("manage.video_scan.cache_label")}:{" "}
                    {state()?.cache_root || "-"}
                  </Text>
                </Show>
              </VStack>
            </Box>

            {/* 失败清单 */}
            <Box bgColor="$neutral1" rounded="$lg" border="1px solid $neutral4">
              <HStack
                px="$4"
                py="$3"
                borderBottom="1px solid $neutral4"
                justifyContent="space-between"
              >
                <VStack alignItems="flex-start" spacing="2px">
                  <Heading size="sm">
                    {t("manage.video_scan.failures_title")}
                  </Heading>
                  <Text fontSize="$xs" color="$neutral11">
                    {t("manage.video_scan.failures_desc")}
                  </Text>
                </VStack>
                <Button
                  size="sm"
                  variant="ghost"
                  loading={clearing()}
                  onClick={clearFailures}
                  disabled={failures().length === 0}
                >
                  {t("manage.video_scan.clear_failures")}
                </Button>
              </HStack>
              <Show
                when={failures().length > 0}
                fallback={
                  <Text p="$4" fontSize="$sm" color="$neutral11">
                    {t("manage.video_scan.no_failures")}
                  </Text>
                }
              >
                <Table>
                  <Thead>
                    <Tr>
                      <Th>{t("manage.video_scan.col_path")}</Th>
                      <Th>{t("manage.video_scan.col_reason")}</Th>
                      <Th>{t("manage.video_scan.col_time")}</Th>
                    </Tr>
                  </Thead>
                  <Tbody>
                    <For each={failures()}>
                      {(f) => (
                        <Tr>
                          <Td>
                            <Text
                              fontSize="$sm"
                              css={{ wordBreak: "break-all" }}
                            >
                              {f.path}
                            </Text>
                          </Td>
                          <Td>
                            <Text fontSize="$sm">{f.reason}</Text>
                            <Text fontSize="$xs" color="$neutral11">
                              {f.message}
                            </Text>
                          </Td>
                          <Td>
                            <Text fontSize="$xs" color="$neutral11">
                              {f.timestamp}
                            </Text>
                          </Td>
                        </Tr>
                      )}
                    </For>
                  </Tbody>
                </Table>
              </Show>
            </Box>
          </VStack>
        </TabPanel>

        {/* ---------------- 运行日志 ---------------- */}
        <TabPanel>
          <VStack pt="$4" spacing="$4" alignItems="stretch">
            <Box bgColor="$neutral1" rounded="$lg" border="1px solid $neutral4">
              <HStack
                px="$4"
                py="$3"
                borderBottom="1px solid $neutral4"
                justifyContent="space-between"
                flexWrap="wrap"
                gap="$2"
              >
                <HStack spacing="$2" alignItems="center">
                  <TbTerminal2 />
                  <VStack alignItems="flex-start" spacing="0">
                    <Heading size="sm">{t("manage.video_scan.log_title")}</Heading>
                    <Text fontSize="$xs" color="$neutral11">
                      {t("manage.video_scan.log_desc")}
                    </Text>
                  </VStack>
                </HStack>
                <HStack spacing="$3" flexWrap="wrap" alignItems="center">
                  <FormControl
                    display="flex"
                    alignItems="center"
                    gap="$2"
                    w="auto"
                  >
                    <FormLabel m="0">{t("manage.video_scan.log_level")}</FormLabel>
                    <Box w="160px">
                      <Select
                        value={logLevel()}
                        onChange={(v) => {
                          setLogLevel(v)
                          loadLogs()
                        }}
                      >
                        <SelectTrigger>
                          <SelectValue />
                          <SelectIcon />
                        </SelectTrigger>
                        <SelectContent>
                          <SelectListbox>
                            <For each={LOG_LEVELS}>
                              {(lv) => (
                                <SelectOption value={lv.value}>
                                  <SelectOptionText>
                                    {t(
                                      `manage.video_scan.level_${lv.label}`,
                                    )}
                                  </SelectOptionText>
                                  <SelectOptionIndicator />
                                </SelectOption>
                              )}
                            </For>
                          </SelectListbox>
                        </SelectContent>
                      </Select>
                    </Box>
                  </FormControl>
                  <FormControl
                    display="flex"
                    alignItems="center"
                    gap="$2"
                    w="auto"
                  >
                    <FormLabel m="0">{t("manage.video_scan.log_limit")}</FormLabel>
                    <Box w="100px">
                      <Select
                        value={String(logLimit())}
                        onChange={(v) => {
                          setLogLimit(Number(v) || 200)
                          loadLogs()
                        }}
                      >
                        <SelectTrigger>
                          <SelectValue />
                          <SelectIcon />
                        </SelectTrigger>
                        <SelectContent>
                          <SelectListbox>
                            <For each={LOG_LIMITS}>
                              {(n) => (
                                <SelectOption value={String(n)}>
                                  <SelectOptionText>{n}</SelectOptionText>
                                  <SelectOptionIndicator />
                                </SelectOption>
                              )}
                            </For>
                          </SelectListbox>
                        </SelectContent>
                      </Select>
                    </Box>
                  </FormControl>
                  <FormControl
                    display="flex"
                    alignItems="center"
                    gap="$2"
                    w="auto"
                  >
                    <FormLabel m="0">
                      {t("manage.video_scan.log_auto_refresh")}
                    </FormLabel>
                    <Switch
                      checked={logAuto()}
                      onChange={(e) => setLogAuto(e.currentTarget.checked)}
                    />
                  </FormControl>
                  <Button
                    size="sm"
                    variant="subtle"
                    leftIcon={<TbRefresh />}
                    loading={logsLoading()}
                    onClick={() => loadLogs()}
                  >
                    {t("manage.video_scan.log_refresh")}
                  </Button>
                </HStack>
              </HStack>

              <Show when={!logsEnabled()}>
                <Box p="$4">
                  <Alert status="warning" variant="subtle">
                    <AlertIcon />
                    <AlertDescription>
                      <HStack
                        spacing="$3"
                        alignItems="center"
                        flexWrap="wrap"
                      >
                        <Text fontSize="$sm">
                          {t("manage.video_scan.log_disabled")}
                        </Text>
                        <Button size="xs" onClick={() => setTab(2)}>
                          {t("manage.video_scan.log_show_settings")}
                        </Button>
                      </HStack>
                    </AlertDescription>
                  </Alert>
                </Box>
              </Show>

              <Box
                p="$3"
                maxH="60vh"
                overflowY="auto"
                fontFamily="$mono"
                fontSize="$xs"
                bgColor="$neutral2"
                rounded="0 0 $lg $lg"
              >
                <Show
                  when={logs().length > 0}
                  fallback={
                    <Text p="$2" fontSize="$sm" color="$neutral11">
                      {t("manage.video_scan.log_empty")}
                    </Text>
                  }
                >
                  <VStack alignItems="stretch" spacing="0">
                    <For each={logs()}>
                      {(entry) => (
                        <HStack
                          spacing="$2"
                          alignItems="flex-start"
                          py="$1"
                          css={{
                            borderBottom: "1px solid var(--hope-colors-neutral4)",
                          }}
                        >
                          <Text
                            flexShrink="0"
                            color="$neutral10"
                            css={{ whiteSpace: "nowrap" }}
                          >
                            {entry.time?.replace("T", " ").slice(0, 19)}
                          </Text>
                          <Badge
                            flexShrink="0"
                            colorScheme={levelScheme(entry.level)}
                            css={{ textTransform: "uppercase" }}
                          >
                            {entry.level.slice(0, 4)}
                          </Badge>
                          <Text
                            css={{
                              whiteSpace: "pre-wrap",
                              wordBreak: "break-all",
                            }}
                          >
                            {entry.message}
                          </Text>
                        </HStack>
                      )}
                    </For>
                  </VStack>
                </Show>
              </Box>
            </Box>
          </VStack>
        </TabPanel>

        {/* ---------------- 高级设置 ---------------- */}
        <TabPanel>
          <VStack pt="$4" spacing="$4" alignItems="stretch">
            <Box bgColor="$neutral1" rounded="$lg" border="1px solid $neutral4">
              <VStack
                px="$4"
                py="$3"
                borderBottom="1px solid $neutral4"
                alignItems="flex-start"
                spacing="2px"
              >
                <Heading size="sm">
                  {t("manage.video_scan.settings_log_title")}
                </Heading>
                <Text fontSize="$xs" color="$neutral11">
                  {t("manage.video_scan.settings_log_desc")}
                </Text>
              </VStack>
              <VStack p="$4" alignItems="stretch" spacing="$4">
                <CommonSettings group={Group.GLOBAL} keys={["log_enabled"]} />
              </VStack>
            </Box>

            <Box bgColor="$neutral1" rounded="$lg" border="1px solid $neutral4">
              <VStack
                px="$4"
                py="$3"
                borderBottom="1px solid $neutral4"
                alignItems="flex-start"
                spacing="2px"
              >
                <Heading size="sm">
                  {t("manage.video_scan.settings_title")}
                </Heading>
                <Text fontSize="$xs" color="$neutral11">
                  {t("manage.video_scan.settings_desc")}
                </Text>
              </VStack>
              <VStack p="$4" alignItems="stretch" spacing="$5">
                <VStack alignItems="stretch" spacing="$3">
                  <Text fontWeight="$semibold">
                    {t("manage.video_scan.settings_basic")}
                  </Text>
                  <CommonSettings
                    group={Group.VIDEO_THUMB}
                    keys={THUMB_KEYS_BASIC}
                  />
                </VStack>
                <VStack alignItems="stretch" spacing="$3">
                  <Text fontWeight="$semibold">
                    {t("manage.video_scan.settings_limits")}
                  </Text>
                  <CommonSettings
                    group={Group.VIDEO_THUMB}
                    keys={THUMB_KEYS_LIMITS}
                  />
                </VStack>
              </VStack>
            </Box>
          </VStack>
        </TabPanel>
      </Tabs>

      <Modal size="xl" opened={tree.isOpen()} onClose={tree.onClose}>
        <ModalOverlay />
        <ModalContent>
          <ModalCloseButton />
          <ModalHeader>{t("manage.video_scan.choose_folder")}</ModalHeader>
          <ModalBody>
            <Show
              when={tree.isOpen()}
              fallback={
                <HStack justifyContent="center" py="$8">
                  <Spinner />
                </HStack>
              }
            >
              <EnhancedFolderTree
                forceRoot
                onChange={(p) => setPath(p)}
                showHiddenFolder={true}
              />
            </Show>
          </ModalBody>
          <ModalFooter display="flex" gap="$2">
            <Button onClick={tree.onClose} colorScheme="neutral">
              {t("global.cancel")}
            </Button>
            <Button onClick={tree.onClose} colorScheme="primary">
              {t("global.confirm")}
            </Button>
          </ModalFooter>
        </ModalContent>
      </Modal>
    </VStack>
  )
}

export default ForkPage
