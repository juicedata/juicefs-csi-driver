/**
 * Copyright 2026 Juicedata Inc
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import {
  DeleteOutlined,
  LockOutlined,
  PlusOutlined,
  ReloadOutlined,
  RollbackOutlined,
} from '@ant-design/icons'
import Editor from '@monaco-editor/react'
import {
  Alert,
  Badge,
  Button,
  Empty,
  Input,
  message,
  Space,
  Spin,
  Tag,
  Tooltip,
  Typography,
} from 'antd'
import { editor } from 'monaco-editor'
import { FormattedMessage, useIntl } from 'react-intl'

import {
  applyPodMountOptions,
  MountOptionsState,
  usePodMountOptions,
  useWebsocket,
} from '@/hooks/use-api'

interface OptionRow {
  id: number
  key: string
  value: string
}

const MAX_LIVE_LOG_CHARS = 200_000

function appendBoundedLogs(prev: string, chunk: string): string {
  const next = prev + chunk
  if (next.length <= MAX_LIVE_LOG_CHARS) {
    return next
  }
  const cut = next.slice(next.length - MAX_LIVE_LOG_CHARS)
  const firstNewline = cut.indexOf('\n')
  return firstNewline >= 0 ? cut.slice(firstNewline + 1) : cut
}

const QUICK_PRESETS: Array<{ label: string; key: string; value: string }> = [
  { label: 'verbose', key: 'verbose', value: '' },
  { label: 'buffer-size=1024', key: 'buffer-size', value: '1024' },
  { label: 'prefetch=4', key: 'prefetch', value: '4' },
  { label: 'max-uploads=50', key: 'max-uploads', value: '50' },
  { label: 'cache-size=204800', key: 'cache-size', value: '204800' },
  { label: 'attr-cache=10s', key: 'attr-cache', value: '10s' },
  { label: 'entry-cache=10s', key: 'entry-cache', value: '10s' },
]

function splitOption(raw: string): { key: string; value: string } {
  const trimmed = raw.trim()
  const eqIdx = trimmed.indexOf('=')
  if (eqIdx < 0) {
    return { key: trimmed, value: '' }
  }
  return {
    key: trimmed.slice(0, eqIdx).trim(),
    value: trimmed.slice(eqIdx + 1).trim(),
  }
}

function formatOption(key: string, value: string): string {
  const k = key.trim()
  const v = value.trim()
  return v === '' ? k : `${k}=${v}`
}

function sameOptionList(a: string[], b: string[]): boolean {
  if (a.length !== b.length) {
    return false
  }
  const sa = [...a].sort()
  const sb = [...b].sort()
  return sa.every((v, idx) => v === sb[idx])
}

const MountOptionsTab: React.FC<{
  namespace: string
  name: string
  container: string
  active: boolean
}> = ({ namespace, name, container, active }) => {
  const intl = useIntl()
  const { data, error, isLoading, mutate } = usePodMountOptions(
    namespace,
    name,
    container,
    active,
  )

  const nextIdRef = useRef(1)
  const [rows, setRows] = useState<OptionRow[]>([])
  const [submitting, setSubmitting] = useState(false)
  const [actionError, setActionError] = useState<string>('')

  const [showLogPanel, setShowLogPanel] = useState(false)
  const [watchingLogs, setWatchingLogs] = useState(false)
  const [liveLogs, setLiveLogs] = useState<string>('')
  const [logEditor, setLogEditor] =
    useState<editor.IStandaloneCodeEditor | null>(null)
  const [autoReveal, setAutoReveal] = useState(true)

  useWebsocket(
    `/api/v1/ws/pod/${namespace}/${name}/${container}/logs`,
    {
      queryParams: {
        previous: 'false',
        sinceSeconds: '2',
        tailLines: '20',
      },
      onMessage: (msg) => {
        if (logEditor) {
          const model = logEditor.getModel()
          if (model) {
            const visibleRange = logEditor.getVisibleRanges()[0]
            if (
              visibleRange &&
              visibleRange.endLineNumber < model.getLineCount() - 2
            ) {
              setAutoReveal(false)
            } else {
              setAutoReveal(true)
            }
          }
        }
        setLiveLogs((prev) => appendBoundedLogs(prev, msg.data))
      },
    },
    active && showLogPanel && watchingLogs,
  )

  useEffect(() => {
    if (!logEditor || !autoReveal) return
    const model = logEditor.getModel()
    if (!model) return
    logEditor.revealLine(model.getLineCount())
  }, [liveLogs, logEditor, autoReveal])

  useEffect(() => {
    if (!active) {
      setWatchingLogs(false)
    }
  }, [active])

  const appendLocalLogLine = (text: string) => {
    const ts = new Date().toLocaleTimeString('zh-CN', { hour12: false })
    setAutoReveal(true)
    setLiveLogs((prev) => {
      const prefix = prev && !prev.endsWith('\n') ? '\n' : ''
      return appendBoundedLogs(prev, `${prefix}>>> [${ts}] ${text}\n`)
    })
  }

  const lockedSet = useMemo(
    () => new Set(data?.lockedKeys ?? []),
    [data?.lockedKeys],
  )

  const syncRowsFromOptions = useCallback(
    (options?: string[], lockedKeys?: string[]) => {
      if (!options) {
        setRows([])
        return
      }
      const locked = new Set(lockedKeys ?? [])
      const nextRows: OptionRow[] = []
      for (const opt of options) {
        const { key, value } = splitOption(opt)
        if (!key || locked.has(key)) {
          continue
        }
        nextRows.push({
          id: nextIdRef.current++,
          key,
          value,
        })
      }
      setRows(nextRows)
    },
    [],
  )

  const syncRowsFromState = useCallback(
    (state?: MountOptionsState) => {
      syncRowsFromOptions(state?.currentOptions, state?.lockedKeys)
    },
    [syncRowsFromOptions],
  )

  useEffect(() => {
    if (data) {
      syncRowsFromState(data)
      setActionError('')
    }
  }, [data, syncRowsFromState])

  const lockedBaselineOptions = useMemo(() => {
    if (!data) return []
    return (data.currentOptions ?? []).filter((opt) =>
      lockedSet.has(splitOption(opt).key),
    )
  }, [data, lockedSet])

  const baselineTunableMap = useMemo(() => {
    const map = new Map<string, string>()
    for (const opt of data?.baselineOptions ?? []) {
      const { key } = splitOption(opt)
      if (key && !lockedSet.has(key)) {
        map.set(key, opt)
      }
    }
    return map
  }, [data?.baselineOptions, lockedSet])

  const currentDraftOptions = useMemo(() => {
    const tunable = rows
      .filter((r) => r.key.trim() !== '')
      .map((r) => formatOption(r.key, r.value))
    return [...lockedBaselineOptions, ...tunable]
  }, [lockedBaselineOptions, rows])

  const hasDraftChanges = useMemo(() => {
    if (!data) return false
    return !sameOptionList(currentDraftOptions, data.currentOptions ?? [])
  }, [currentDraftOptions, data])

  const differsFromBaseline = useMemo(() => {
    if (!data) return false
    return !sameOptionList(currentDraftOptions, data.baselineOptions ?? [])
  }, [currentDraftOptions, data])

  const removedBaselineOptions = useMemo(() => {
    const presentKeys = new Set(
      rows.map((r) => r.key.trim()).filter((k) => k !== ''),
    )
    const removed: string[] = []
    baselineTunableMap.forEach((rawOpt, key) => {
      if (!presentKeys.has(key)) {
        removed.push(rawOpt)
      }
    })
    return removed
  }, [baselineTunableMap, rows])

  const handleAddRow = (presetKey = '', presetValue = '') => {
    if (presetKey) {
      const existingIdx = rows.findIndex((r) => r.key.trim() === presetKey)
      if (existingIdx >= 0) {
        return
      }
    }
    setRows((prev) => [
      ...prev,
      {
        id: nextIdRef.current++,
        key: presetKey,
        value: presetValue,
      },
    ])
  }

  const handleUpdateRow = (
    id: number,
    field: 'key' | 'value',
    val: string,
  ) => {
    setRows((prev) =>
      prev.map((row) => (row.id === id ? { ...row, [field]: val } : row)),
    )
  }

  const handleRemoveRow = (id: number) => {
    setRows((prev) => prev.filter((row) => row.id !== id))
  }

  const startLiveLogStream = (banner: string) => {
    setShowLogPanel(true)
    setWatchingLogs(true)
    appendLocalLogLine(banner)
  }

  const handleApply = async () => {
    for (const row of rows) {
      const k = row.key.trim()
      if (!k && row.value.trim()) {
        setActionError('Option name cannot be empty')
        return
      }
      if (k && lockedSet.has(k)) {
        setActionError(
          `Mount option "${k}" is locked and cannot be modified dynamically`,
        )
        return
      }
    }

    setSubmitting(true)
    setActionError('')
    startLiveLogStream(
      `${intl.formatMessage({ id: 'mountOptionsApply' })}: -o ${currentDraftOptions.join(',')}`,
    )
    try {
      const res = await applyPodMountOptions(namespace, name, container, {
        options: currentDraftOptions,
      })
      await mutate(res.state, false)
      syncRowsFromState(res.state)
      appendLocalLogLine(
        `${intl.formatMessage({ id: 'mountOptionsApplySuccess' })} (Worker PID: ${res.state.workerPid})`,
      )
      message.success(intl.formatMessage({ id: 'mountOptionsApplySuccess' }))
    } catch (e) {
      const errMsg = e instanceof Error ? e.message : String(e)
      setActionError(errMsg)
      appendLocalLogLine(`ERROR: ${errMsg}`)
    } finally {
      setSubmitting(false)
    }
  }

  const handleReset = () => {
    if (!data) return
    setActionError('')
    syncRowsFromOptions(data.baselineOptions, data.lockedKeys)
  }

  if (isLoading && !data) {
    return (
      <div style={{ padding: '48px 0', textAlign: 'center' }}>
        <Spin />
      </div>
    )
  }

  if (error && !data) {
    return (
      <Alert
        type="error"
        showIcon
        message={error instanceof Error ? error.message : String(error)}
        action={
          <Button size="small" onClick={() => mutate()}>
            Retry
          </Button>
        }
      />
    )
  }

  const supported = Boolean(data?.supported)

  return (
    <div
      style={{
        display: 'flex',
        flexDirection: 'column',
        gap: 14,
        height: '100%',
        minHeight: 0,
        overflowY: showLogPanel ? 'hidden' : 'auto',
      }}
    >
      <Alert
        style={{ flexShrink: 0 }}
        type="info"
        showIcon
        message={<FormattedMessage id="mountOptionsTempBanner" />}
      />

      {data && !supported ? (
        <Alert
          style={{ flexShrink: 0 }}
          type="warning"
          showIcon
          message={data.reason || 'Smooth mount option tuning is not supported'}
        />
      ) : null}

      {actionError ? (
        <Alert
          style={{ flexShrink: 0 }}
          type="error"
          showIcon
          closable
          onClose={() => setActionError('')}
          message={
            <pre
              style={{
                margin: 0,
                whiteSpace: 'pre-wrap',
                fontFamily: 'monospace',
                fontSize: 12,
              }}
            >
              {actionError}
            </pre>
          }
        />
      ) : null}

      {data ? (
        <Space wrap size={[8, 8]} style={{ flexShrink: 0 }}>
          {data.workerPid ? (
            <Tag color="blue">Worker PID: {data.workerPid}</Tag>
          ) : null}
          {data.supervisorPid ? (
            <Tag>Supervisor PID: {data.supervisorPid}</Tag>
          ) : null}
          {data.workerVersion ? (
            <Tag>Version: {data.workerVersion}</Tag>
          ) : null}
          {data.modified ? (
            <Tooltip
              title={intl.formatMessage({ id: 'mountOptionsModifiedHint' })}
            >
              <Tag color="orange">
                <FormattedMessage id="mountOptionsModifiedTag" />
              </Tag>
            </Tooltip>
          ) : null}
        </Space>
      ) : null}

      {lockedBaselineOptions.length > 0 ? (
        <div style={{ flexShrink: 0 }}>
          <Typography.Text
            type="secondary"
            style={{ display: 'block', marginBottom: 6, fontSize: 12 }}
          >
            <FormattedMessage id="mountOptionsLockedLabel" />
          </Typography.Text>
          <Space wrap size={[6, 6]}>
            {lockedBaselineOptions.map((opt) => (
              <Tag key={opt} icon={<LockOutlined />}>
                {opt}
              </Tag>
            ))}
          </Space>
        </div>
      ) : null}

      <div style={{ flexShrink: 0 }}>
        <Typography.Text
          strong
          style={{ display: 'block', marginBottom: 8, fontSize: 13 }}
        >
          <FormattedMessage id="mountOptionsTunableLabel" />
        </Typography.Text>

        {rows.length === 0 ? (
          <Empty
            image={Empty.PRESENTED_IMAGE_SIMPLE}
            description={<FormattedMessage id="mountOptionsEmpty" />}
            style={{ margin: '12px 0' }}
          />
        ) : (
          <div
            style={{
              maxHeight: showLogPanel ? 200 : 'calc(100vh - 380px)',
              overflowY: 'auto',
              paddingRight: 4,
            }}
          >
            <Space direction="vertical" size={8} style={{ width: '100%' }}>
              {rows.map((row) => {
                const trimmedKey = row.key.trim()
                const formatted = trimmedKey
                  ? formatOption(row.key, row.value)
                  : ''
                const baseRaw = trimmedKey
                  ? baselineTunableMap.get(trimmedKey)
                  : undefined
                const isAdded = Boolean(trimmedKey && baseRaw === undefined)
                const isModified = Boolean(
                  trimmedKey && baseRaw !== undefined && baseRaw !== formatted,
                )

                return (
                  <div
                    key={row.id}
                    style={{
                      display: 'flex',
                      gap: 8,
                      alignItems: 'center',
                    }}
                  >
                    <Input
                      style={{ width: '38%' }}
                      disabled={!supported || submitting}
                      placeholder={intl.formatMessage({
                        id: 'mountOptionsKeyPlaceholder',
                      })}
                      value={row.key}
                      onChange={(e) =>
                        handleUpdateRow(row.id, 'key', e.target.value)
                      }
                    />
                    <span style={{ color: '#999' }}>=</span>
                    <Input
                      style={{ flex: 1 }}
                      disabled={!supported || submitting}
                      placeholder={intl.formatMessage({
                        id: 'mountOptionsValuePlaceholder',
                      })}
                      value={row.value}
                      onChange={(e) =>
                        handleUpdateRow(row.id, 'value', e.target.value)
                      }
                    />
                    <div style={{ minWidth: 68, textAlign: 'center' }}>
                      {isAdded ? (
                        <Tag color="green" style={{ margin: 0 }}>
                          <FormattedMessage id="mountOptionsTagAdded" />
                        </Tag>
                      ) : isModified ? (
                        <Tooltip
                          title={intl.formatMessage(
                            { id: 'mountOptionsBaselineValue' },
                            { value: baseRaw },
                          )}
                        >
                          <Tag color="orange" style={{ margin: 0 }}>
                            <FormattedMessage id="mountOptionsTagModified" />
                          </Tag>
                        </Tooltip>
                      ) : null}
                    </div>
                    <Button
                      type="text"
                      danger
                      icon={<DeleteOutlined />}
                      disabled={!supported || submitting}
                      onClick={() => handleRemoveRow(row.id)}
                    />
                  </div>
                )
              })}
            </Space>
          </div>
        )}

        {removedBaselineOptions.length > 0 && supported ? (
          <div style={{ marginTop: 10 }}>
            <Typography.Text
              type="secondary"
              style={{ fontSize: 12, marginRight: 8 }}
            >
              <FormattedMessage id="mountOptionsRemovedBaseline" />
            </Typography.Text>
            <Space wrap size={[6, 6]}>
              {removedBaselineOptions.map((rawOpt) => {
                const { key, value } = splitOption(rawOpt)
                return (
                  <Tag
                    key={rawOpt}
                    style={{ cursor: 'pointer', borderStyle: 'dashed' }}
                    onClick={() => handleAddRow(key, value)}
                  >
                    + {rawOpt}
                  </Tag>
                )
              })}
            </Space>
          </div>
        ) : null}

        {supported ? (
          <div style={{ marginTop: 12 }}>
            <Space wrap size={[8, 8]} align="center">
              <Button
                size="small"
                type="dashed"
                icon={<PlusOutlined />}
                disabled={submitting}
                onClick={() => handleAddRow()}
              >
                <FormattedMessage id="mountOptionsAddRow" />
              </Button>
              <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                <FormattedMessage id="mountOptionsQuickAdd" />
              </Typography.Text>
              {QUICK_PRESETS.map((preset) => {
                const exists = rows.some((r) => r.key.trim() === preset.key)
                return (
                  <Tag
                    key={preset.key}
                    color={exists ? 'default' : 'geekblue'}
                    style={{
                      cursor: exists || submitting ? 'not-allowed' : 'pointer',
                      opacity: exists ? 0.5 : 1,
                    }}
                    onClick={() => {
                      if (!exists && !submitting) {
                        handleAddRow(preset.key, preset.value)
                      }
                    }}
                  >
                    + {preset.label}
                  </Tag>
                )
              })}
            </Space>
          </div>
        ) : null}
      </div>

      <div
        style={{
          flexShrink: 0,
          display: 'flex',
          justifyContent: 'space-between',
          alignItems: 'center',
          paddingTop: 8,
          borderTop: '1px solid #f0f0f0',
        }}
      >
        <Button
          icon={<ReloadOutlined />}
          disabled={submitting}
          loading={isLoading}
          onClick={() => mutate()}
        />
        <Space>
          <Button
            icon={<RollbackOutlined />}
            disabled={!supported || !differsFromBaseline || submitting}
            onClick={handleReset}
          >
            <FormattedMessage id="mountOptionsReset" />
          </Button>
          <Button
            type="primary"
            loading={submitting}
            disabled={!supported || !hasDraftChanges}
            onClick={handleApply}
          >
            {submitting ? (
              <FormattedMessage id="mountOptionsApplying" />
            ) : (
              <FormattedMessage id="mountOptionsApply" />
            )}
          </Button>
        </Space>
      </div>

      {showLogPanel ? (
        <div
          style={{
            flex: 1,
            minHeight: 160,
            display: 'flex',
            flexDirection: 'column',
            border: '1px solid #f0f0f0',
            borderRadius: 6,
            overflow: 'hidden',
          }}
        >
          <div
            style={{
              flexShrink: 0,
              display: 'flex',
              justifyContent: 'space-between',
              alignItems: 'center',
              padding: '6px 12px',
              background: '#fafafa',
              borderBottom: '1px solid #f0f0f0',
            }}
          >
            <Space size={10}>
              <Typography.Text strong style={{ fontSize: 12 }}>
                <FormattedMessage id="mountOptionsExecLogs" />
              </Typography.Text>
              <Badge
                status={watchingLogs ? 'processing' : 'default'}
                text={
                  <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                    <FormattedMessage
                      id={
                        watchingLogs
                          ? 'mountOptionsLogStreaming'
                          : 'mountOptionsLogPaused'
                      }
                    />
                  </Typography.Text>
                }
              />
            </Space>
            <Space size={6}>
              <Button
                size="small"
                onClick={() => setWatchingLogs((prev) => !prev)}
              >
                <FormattedMessage
                  id={
                    watchingLogs
                      ? 'mountOptionsLogPause'
                      : 'mountOptionsLogResume'
                  }
                />
              </Button>
              <Button size="small" onClick={() => setLiveLogs('')}>
                <FormattedMessage id="mountOptionsLogClear" />
              </Button>
            </Space>
          </div>
          <div style={{ flex: 1, minHeight: 0 }}>
            <Editor
              height="100%"
              defaultLanguage="shell"
              onMount={(ed) => {
                setLogEditor(ed)
              }}
              options={{
                automaticLayout: true,
                wordWrap: 'on',
                readOnly: true,
                theme: 'vs-light',
                scrollBeyondLastLine: false,
                minimap: { enabled: false },
                fontSize: 12,
              }}
              value={liveLogs}
            />
          </div>
        </div>
      ) : null}
    </div>
  )
}

export default MountOptionsTab
