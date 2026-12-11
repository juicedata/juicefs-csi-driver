/*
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

import React, { useEffect, useMemo, useState } from 'react'
import { ArrowRightOutlined, CopyOutlined } from '@ant-design/icons'
import {
  Alert,
  Button,
  Drawer,
  Empty,
  message,
  Select,
  Space,
  Spin,
  Table,
  Tag,
  Typography,
} from 'antd'
import { FormattedMessage, useIntl } from 'react-intl'

import {
  ConfigPreviewResponse,
  FieldSource,
  MatchedPatchInfo,
  useConfigPreview,
} from '@/hooks/cm-api.ts'
import { usePVCsBasicInfo } from '@/hooks/pv-api.ts'
import { useNodes } from '@/hooks/use-api.ts'
import { formatMatchExpressions } from '@/utils/patch-analysis.ts'

const { Text } = Typography

function summarizeOriginSelector(
  patch: MatchedPatchInfo,
  allLabel: string,
): string {
  const parts: string[] = []
  if (patch.pvcSelector?.matchName) {
    parts.push(`PVC: ${patch.pvcSelector.matchName}`)
  }
  if (patch.pvcSelector?.matchStorageClassName) {
    parts.push(`SC: ${patch.pvcSelector.matchStorageClassName}`)
  }
  if (
    patch.pvcSelector?.matchLabels &&
    Object.keys(patch.pvcSelector.matchLabels).length > 0
  ) {
    parts.push(
      Object.entries(patch.pvcSelector.matchLabels)
        .map(([k, v]) => `${k}=${v}`)
        .join(', '),
    )
  }
  if (patch.pvcSelector?.matchExpressions?.length) {
    parts.push(formatMatchExpressions(patch.pvcSelector.matchExpressions))
  }
  if (parts.length === 0) {
    parts.push(allLabel)
  }
  if (
    patch.nodeSelector?.matchLabels &&
    Object.keys(patch.nodeSelector.matchLabels).length > 0
  ) {
    parts.push(
      `Node: ${Object.entries(patch.nodeSelector.matchLabels)
        .map(([k, v]) => `${k}=${v}`)
        .join(', ')}`,
    )
  } else if (patch.nodeSelector?.matchExpressions?.length) {
    parts.push(
      `Node: ${formatMatchExpressions(patch.nodeSelector.matchExpressions)}`,
    )
  }
  return parts.join(' · ')
}

function copyText(text: string): Promise<void> {
  if (navigator.clipboard?.writeText) {
    return navigator.clipboard.writeText(text)
  }
  return new Promise((resolve, reject) => {
    const textarea = document.createElement('textarea')
    textarea.value = text
    textarea.style.position = 'fixed'
    textarea.style.opacity = '0'
    document.body.appendChild(textarea)
    textarea.select()
    try {
      const ok = document.execCommand('copy')
      document.body.removeChild(textarea)
      if (ok) {
        resolve()
      } else {
        reject(new Error('Copy command failed'))
      }
    } catch (err) {
      document.body.removeChild(textarea)
      reject(err)
    }
  })
}

const ConfigPreviewDrawer: React.FC<{
  open: boolean
  onClose: () => void
  configData?: string
  isDraft: boolean
}> = ({ open, onClose, configData, isDraft }) => {
  const intl = useIntl()
  const { data: pvcData } = usePVCsBasicInfo(open)
  const { data: nodes } = useNodes(open)
  const [previewState, previewActions] = useConfigPreview()
  const [selectedPVC, setSelectedPVC] = useState<string>()
  const [selectedNode, setSelectedNode] = useState<string>()
  const [result, setResult] = useState<ConfigPreviewResponse | null>(null)
  const [errorMsg, setErrorMsg] = useState<string>()

  const pvcOptions = useMemo(
    () =>
      (pvcData?.pvcs ?? [])
        .map((p) => ({
          value: `${p.namespace}/${p.name}`,
          label: `${p.namespace}/${p.name}`,
        }))
        .sort((a, b) => a.label.localeCompare(b.label)),
    [pvcData?.pvcs],
  )

  const nodeOptions = useMemo(
    () =>
      (nodes ?? [])
        .map((n) => n.metadata?.name || '')
        .filter(Boolean)
        .sort()
        .map((name) => ({ value: name, label: name })),
    [nodes],
  )

  useEffect(() => {
    if (!open || !selectedPVC) {
      return
    }
    const slash = selectedPVC.indexOf('/')
    if (slash <= 0) return
    const pvcNamespace = selectedPVC.slice(0, slash)
    const pvcName = selectedPVC.slice(slash + 1)

    let cancelled = false
    setErrorMsg(undefined)
    const timer = window.setTimeout(() => {
      previewActions
        .execute({
          configYaml: configData ?? '',
          pvcNamespace,
          pvcName,
          nodeName: selectedNode || '',
        })
        .then((res) => {
          if (!cancelled) setResult(res)
        })
        .catch((err) => {
          if (!cancelled) {
            setResult(null)
            setErrorMsg((err as Error).message || String(err))
          }
        })
    }, 200)

    return () => {
      cancelled = true
      window.clearTimeout(timer)
    }
  }, [open, selectedPVC, selectedNode, configData, previewActions])

  const allLabel = intl.formatMessage({ id: 'allPVC' })

  const sourceColumns = [
    {
      title: <FormattedMessage id="previewField" />,
      dataIndex: 'field',
      key: 'field',
      render: (field: string) => <span className="inlinecode">{field}</span>,
    },
    {
      title: <FormattedMessage id="previewSourcePatch" />,
      dataIndex: 'patchIndex',
      key: 'patchIndex',
      width: 140,
      render: (idx: number, record: FieldSource) => {
        const sources =
          record.contributors && record.contributors.length > 0
            ? record.contributors
            : [idx]
        return (
          <Space size={4} wrap>
            {sources.map((s) => (
              <Tag key={s} color="blue" style={{ marginInlineEnd: 0 }}>
                #{s + 1}
              </Tag>
            ))}
          </Space>
        )
      },
    },
    {
      title: <FormattedMessage id="previewMergeMode" />,
      dataIndex: 'mode',
      key: 'mode',
      width: 130,
      render: (mode: FieldSource['mode']) => (
        <Tag
          color={
            mode === 'merge'
              ? 'cyan'
              : mode === 'append'
                ? 'purple'
                : 'default'
          }
          style={{ marginInlineEnd: 0 }}
        >
          <FormattedMessage id={`mergeMode_${mode}`} />
        </Tag>
      ),
    },
    {
      title: <FormattedMessage id="previewOverridden" />,
      dataIndex: 'overridden',
      key: 'overridden',
      render: (overridden?: number[]) =>
        overridden && overridden.length > 0 ? (
          <Space size={4} wrap>
            {overridden.map((idx) => (
              <Tag key={idx} color="warning" style={{ marginInlineEnd: 0 }}>
                #{idx + 1}
              </Tag>
            ))}
          </Space>
        ) : (
          <Text type="secondary">-</Text>
        ),
    },
  ]

  return (
    <Drawer
      title={
        <Space size={8}>
          <FormattedMessage id="previewEffectiveConfig" />
          {isDraft && (
            <Tag color="processing" style={{ marginInlineEnd: 0 }}>
              <FormattedMessage id="previewDraftTag" />
            </Tag>
          )}
        </Space>
      }
      width="min(760px, 92vw)"
      open={open}
      onClose={onClose}
      destroyOnHidden={false}
    >
      <div className="config-preview-controls">
        <div className="config-preview-control-item">
          <div className="config-preview-label">
            <FormattedMessage id="pvcName" />
          </div>
          <Select
            showSearch
            allowClear
            style={{ width: '100%' }}
            placeholder={intl.formatMessage({ id: 'previewSelectPVC' })}
            value={selectedPVC}
            options={pvcOptions}
            onChange={(val) => {
              setSelectedPVC(val)
              if (!val) setResult(null)
            }}
            optionFilterProp="label"
          />
        </div>
        <div className="config-preview-control-item">
          <div className="config-preview-label">
            <FormattedMessage id="node" /> ({intl.formatMessage({ id: 'optional' })})
          </div>
          <Select
            showSearch
            allowClear
            style={{ width: '100%' }}
            placeholder={intl.formatMessage({ id: 'previewSelectNode' })}
            value={selectedNode}
            options={nodeOptions}
            onChange={(val) => setSelectedNode(val)}
            optionFilterProp="label"
          />
        </div>
      </div>

      {!selectedPVC && (
        <Empty
          style={{ marginTop: 48 }}
          description={<FormattedMessage id="previewEmptyPrompt" />}
        />
      )}

      {selectedPVC && errorMsg && (
        <Alert type="error" showIcon message={errorMsg} style={{ marginTop: 16 }} />
      )}

      {selectedPVC && previewState.status === 'loading' && !result && (
        <div style={{ textAlign: 'center', padding: 48 }}>
          <Spin />
        </div>
      )}

      {selectedPVC && result && (
        <Spin spinning={previewState.status === 'loading'}>
          <div className="config-preview-body">
            <div className="config-preview-meta">
              {result.storageClass && (
                <Tag style={{ marginInlineEnd: 0 }}>
                  SC: {result.storageClass}
                </Tag>
              )}
              {result.pvcLabels &&
                Object.entries(result.pvcLabels).map(([k, v]) => (
                  <Tag key={k} style={{ marginInlineEnd: 0 }}>
                    {k}={v}
                  </Tag>
                ))}
            </div>

            {result.skippedByNode && result.skippedByNode.length > 0 && (
              <Alert
                type="info"
                showIcon
                message={
                  <FormattedMessage
                    id={
                      selectedNode
                        ? 'previewSkippedByNodeMismatch'
                        : 'previewSkippedByNodeUnselected'
                    }
                    values={{
                      patches: result.skippedByNode
                        .map((i) => `#${i + 1}`)
                        .join(', '),
                    }}
                  />
                }
              />
            )}

            <section className="config-preview-section">
              <div className="config-subsection-title">
                <FormattedMessage id="previewMatchChain" />
              </div>
              {result.matchedPatches.length === 0 ? (
                <Text type="secondary">
                  <FormattedMessage id="previewNoMatchedPatch" />
                </Text>
              ) : (
                <div className="config-preview-chain">
                  {result.matchedPatches.map((mp, idx) => (
                    <React.Fragment key={mp.index}>
                      {idx > 0 && (
                        <ArrowRightOutlined className="config-preview-arrow" />
                      )}
                      <div className="config-preview-chain-node">
                        <Tag color="blue" style={{ marginInlineEnd: 0 }}>
                          #{mp.index + 1}
                        </Tag>
                        <span className="config-preview-chain-scope">
                          {summarizeOriginSelector(mp, allLabel)}
                        </span>
                      </div>
                    </React.Fragment>
                  ))}
                </div>
              )}
            </section>

            {result.fieldSources.length > 0 && (
              <section className="config-preview-section">
                <div className="config-subsection-title">
                  <FormattedMessage id="previewFieldSources" />
                </div>
                <Table<FieldSource>
                  size="small"
                  pagination={false}
                  rowKey="field"
                  columns={sourceColumns}
                  dataSource={result.fieldSources}
                />
              </section>
            )}

            <section className="config-preview-section">
              <div className="config-preview-yaml-header">
                <div
                  className="config-subsection-title"
                  style={{ marginBottom: 0 }}
                >
                  <FormattedMessage id="previewEffectiveYaml" />
                </div>
                {result.effectiveYaml && (
                  <Button
                    size="small"
                    icon={<CopyOutlined />}
                    onClick={() => {
                      copyText(result.effectiveYaml)
                        .then(() => {
                          void message.success(
                            intl.formatMessage({ id: 'copied' }),
                          )
                        })
                        .catch(() => {
                          void message.error(
                            intl.formatMessage({ id: 'copyFailed' }),
                          )
                        })
                    }}
                  >
                    <FormattedMessage id="copy" />
                  </Button>
                )}
              </div>
              {result.effectiveYaml ? (
                <pre className="config-preview-yaml">
                  {result.effectiveYaml}
                </pre>
              ) : (
                <Text type="secondary">
                  <FormattedMessage id="previewNoEffectiveFields" />
                </Text>
              )}
            </section>
          </div>
        </Spin>
      )}
    </Drawer>
  )
}

export default ConfigPreviewDrawer
