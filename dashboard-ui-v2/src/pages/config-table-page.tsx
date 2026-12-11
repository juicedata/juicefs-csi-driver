/*
 * Copyright 2025 Juicedata Inc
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

import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import {
  ArrowDownOutlined,
  ArrowUpOutlined,
  CopyOutlined,
  DeleteOutlined,
  ExperimentOutlined,
  InfoCircleOutlined,
  WarningOutlined,
} from '@ant-design/icons'
import {
  FormListActionType,
  ProForm,
  ProFormInstance,
  ProFormList,
} from '@ant-design/pro-components'
import { Alert, Button, Collapse, Popover, Space, Tag } from 'antd'
import { FormattedMessage, useIntl } from 'react-intl'
import YAML, { YAMLParseError } from 'yaml'

import ConfigPreviewDrawer from '@/components/config/config-preview-drawer.tsx'
import {
  GlobalSettingsDetail,
  GlobalSettingsForm,
  HiddenValue,
} from '@/components/config/global-settings.tsx'
import MountPodPatchDetail from '@/components/config/mount-pod-patch-detail.tsx'
import MountPodPatchForm from '@/components/config/mount-pod-patch-form.tsx'
import { useConfigPVCSelector } from '@/hooks/cm-api.ts'
import {
  Config,
  isManagedAnnotationKey,
  mountPodPatch,
  pvcSelector,
  ToConfig,
  ToOriginConfig,
} from '@/types/config.ts'
import { OriginConfig, PVCWithPod } from '@/types/k8s.ts'
import {
  envVarNameRe,
  isValidGoDuration,
  isValidK8sKey,
  isValidLabelValue,
  isValidQuantity,
} from '@/utils/k8s-validation.ts'
import {
  analyzePatchConflicts,
  buildSelectorConfigYamlFromForm,
  formatMatchExpressions,
  getPatchNodeSelector,
  PatchWarning,
} from '@/utils/patch-analysis.ts'

const PatchSummaryTags: React.FC<{
  patch?: mountPodPatch
  pvcs?: PVCWithPod[]
}> = ({ patch, pvcs }) => {
  const tags: React.ReactNode[] = []
  if (patch?.pvcSelector?.matchName) {
    tags.push(
      <Tag key="pvc" style={{ marginInlineEnd: 0 }}>
        PVC: {patch.pvcSelector.matchName}
      </Tag>,
    )
  }
  if (patch?.pvcSelector?.matchStorageClassName) {
    tags.push(
      <Tag key="sc" style={{ marginInlineEnd: 0 }}>
        SC: {patch.pvcSelector.matchStorageClassName}
      </Tag>,
    )
  }
  if (patch?.pvcSelector?.matchLabels?.some((kv) => kv?.key || kv?.value)) {
    tags.push(
      <Tag key="labels" style={{ marginInlineEnd: 0 }}>
        {patch.pvcSelector.matchLabels
          .filter((kv) => kv?.key || kv?.value)
          .map((kv) => `${kv.key}=${kv.value}`)
          .join(', ')}
      </Tag>,
    )
  }
  if (patch?.pvcSelector?.matchExpressions?.length) {
    tags.push(
      <Tag key="exprs" style={{ marginInlineEnd: 0 }}>
        {formatMatchExpressions(patch.pvcSelector.matchExpressions)}
      </Tag>,
    )
  }
  if (tags.length === 0) {
    tags.push(
      <Tag key="all" color="default" style={{ marginInlineEnd: 0 }}>
        <FormattedMessage id="allPVC" />
      </Tag>,
    )
  } else if (pvcs) {
    tags.push(
      <Tag key="count" color="blue" style={{ marginInlineEnd: 0 }}>
        {pvcs.length} PVC
      </Tag>,
    )
  }

  const nodeSelector = getPatchNodeSelector(patch)
  if (nodeSelector?.matchLabels) {
    tags.push(
      <Tag key="node" color="purple" style={{ marginInlineEnd: 0 }}>
        Node:{' '}
        {Object.entries(nodeSelector.matchLabels)
          .map(([k, v]) => `${k}=${v}`)
          .join(', ')}
      </Tag>,
    )
  } else if (nodeSelector?.matchExpressions?.length) {
    tags.push(
      <Tag key="node-expr" color="purple" style={{ marginInlineEnd: 0 }}>
        NodeSelector
      </Tag>,
    )
  }

  return (
    <Space size={6} wrap>
      {tags}
    </Space>
  )
}

const formatWarningText = (
  w: PatchWarning,
  intl: ReturnType<typeof useIntl>,
): string => {
  switch (w.kind) {
    case 'catchAllOverrides':
      return intl.formatMessage(
        { id: 'patchWarnCatchAllOverrides' },
        {
          patch: `#${w.patchIndex + 1}`,
          target: `#${(w.targetIndex ?? 0) + 1}`,
          fields: (w.fields ?? []).join(', '),
        },
      )
    case 'catchAllOrder':
      return intl.formatMessage(
        { id: 'patchWarnCatchAllOrder' },
        { patch: `#${w.patchIndex + 1}` },
      )
    case 'sameScopeOverrides':
      return intl.formatMessage(
        { id: 'patchWarnSameScopeOverrides' },
        {
          patch: `#${w.patchIndex + 1}`,
          target: `#${(w.targetIndex ?? 0) + 1}`,
          fields: (w.fields ?? []).join(', '),
        },
      )
    case 'scIgnoresLabels':
      return intl.formatMessage(
        { id: 'patchWarnSCIgnoresLabels' },
        { patch: `#${w.patchIndex + 1}` },
      )
  }
}

export type ConfigFormBridge = {
  validate: () => Promise<boolean>
  serialize: () => string | null
}

const ConfigTablePage: React.FC<{
  configData?: string
  savedSelectorYaml: string
  pvcs?: PVCWithPod[][]
  edit: boolean
  expandedSnapshot: Set<number>
  expandedVersion: number
  onToggleExpanded: (index: number, expanded: boolean) => void
  onUpdateExpandedIndices: (updater: (prev: Set<number>) => Set<number>) => void
  onDirty: () => void
  setError: (message: string) => void
  formBridgeRef?: React.MutableRefObject<ConfigFormBridge | null>
}> = (props) => {
  const {
    configData,
    savedSelectorYaml,
    pvcs,
    edit,
    expandedSnapshot,
    expandedVersion,
    onToggleExpanded,
    onUpdateExpandedIndices,
    onDirty,
    setError,
    formBridgeRef,
  } = props
  const intl = useIntl()
  const [draftConfig, setDraftConfig] = useState<Config>()
  const [previewOpen, setPreviewOpen] = useState(false)
  const [previewYaml, setPreviewYaml] = useState<string>('')
  const [showAllWarnings, setShowAllWarnings] = useState(false)

  const formRef = useRef<ProFormInstance>()
  const listActionRef = useRef<FormListActionType>()
  const refreshTimerRef = useRef<number | null>(null)

  const { baseConfig, parseError } = useMemo(() => {
    const raw = configData ?? ''
    if (raw.trim() === '') {
      return { baseConfig: ToConfig({}), parseError: undefined }
    }
    try {
      const oc = (YAML.parse(raw) || {}) as OriginConfig
      return { baseConfig: ToConfig(oc), parseError: undefined }
    } catch (e) {
      return {
        baseConfig: ToConfig({}),
        parseError: (e as YAMLParseError).message,
      }
    }
  }, [configData])

  const prevBaseConfigRef = useRef<Config>(baseConfig)

  useEffect(() => {
    if (parseError) {
      setError(parseError)
    }
  }, [parseError, setError])

  const config = edit ? (draftConfig ?? baseConfig) : baseConfig

  const clearRefreshTimer = useCallback(() => {
    if (refreshTimerRef.current !== null) {
      window.clearTimeout(refreshTimerRef.current)
      refreshTimerRef.current = null
    }
  }, [])

  const serializeForm = useCallback((): string | null => {
    if (parseError) {
      setError(parseError)
      return null
    }
    const allValues = formRef.current?.getFieldsValue(true) as
      | Config
      | undefined
    if (!allValues) return configData ?? ''
    try {
      const oc = ToOriginConfig(allValues)
      return Object.keys(oc).length > 0 ? YAML.stringify(oc) : ''
    } catch (e) {
      setError((e as YAMLParseError).message)
      return null
    }
  }, [configData, parseError, setError])

  const refreshDraftConfigNow = useCallback(() => {
    clearRefreshTimer()
    const allValues = formRef.current?.getFieldsValue(true) as
      | Config
      | undefined
    if (allValues) {
      setDraftConfig(allValues)
    }
  }, [clearRefreshTimer])

  const scheduleDraftConfigRefresh = useCallback(() => {
    clearRefreshTimer()
    refreshTimerRef.current = window.setTimeout(() => {
      refreshTimerRef.current = null
      const allValues = formRef.current?.getFieldsValue(true) as
        | Config
        | undefined
      if (allValues) {
        setDraftConfig(allValues)
      }
    }, 500)
  }, [clearRefreshTimer])

  useEffect(() => {
    clearRefreshTimer()
    setDraftConfig(undefined)
    const baseChanged = prevBaseConfigRef.current !== baseConfig
    prevBaseConfigRef.current = baseConfig
    if (edit && baseChanged && formRef.current) {
      formRef.current.setFieldsValue(baseConfig)
    }
    return clearRefreshTimer
  }, [edit, baseConfig, clearRefreshTimer])

  useEffect(() => {
    if (!formBridgeRef) return
    if (!edit) {
      formBridgeRef.current = null
      return
    }
    formBridgeRef.current = {
      validate: async () => {
        if (parseError) {
          setError(parseError)
          return false
        }
        if (!formRef.current) return true
        try {
          await formRef.current.validateFields()
        } catch (err) {
          const errorFields = (
            err as {
              errorFields?: Array<{ name: (string | number)[]; errors: string[] }>
            }
          )?.errorFields
          const first = errorFields?.[0]
          if (first) {
            formRef.current.scrollToField(first.name)
            if (first.errors?.length) {
              setError(first.errors.join('; '))
            }
          }
          return false
        }
        // Collapsed patches are unmounted (destroyOnHidden), so validate the
        // complete raw form state across all patches before serialization.
        const allValues = formRef.current.getFieldsValue(true) as
          | Config
          | undefined
        const patches = allValues?.mountPodPatches ?? []
        const failPatch = (index: number, msg: string) => {
          onUpdateExpandedIndices((prev) => {
            if (prev.has(index)) return prev
            const next = new Set(prev)
            next.add(index)
            return next
          })
          setError(`#${index + 1}: ${msg}`)
          return false
        }
        for (let i = 0; i < patches.length; i++) {
          const patch = patches[i]
          if (!patch) continue
          if (
            patch.deleteDelay?.trim() &&
            !isValidGoDuration(patch.deleteDelay.trim())
          ) {
            return failPatch(
              i,
              `Invalid duration "${patch.deleteDelay}", examples: 30s, 5m, 1h30m, 0s`,
            )
          }
          if (!patch.clearResources && patch.resources) {
            const checks: Array<[string, unknown]> = [
              ['resources.requests.cpu', patch.resources.requests?.cpu],
              ['resources.requests.memory', patch.resources.requests?.memory],
              ['resources.limits.cpu', patch.resources.limits?.cpu],
              ['resources.limits.memory', patch.resources.limits?.memory],
            ]
            for (const [field, qty] of checks) {
              if (!isValidQuantity(qty)) {
                return failPatch(i, `${field}: invalid quantity "${String(qty)}"`)
              }
            }
          }
          for (const kv of patch.labels ?? []) {
            if (kv?.key && !isValidK8sKey(kv.key)) {
              return failPatch(i, `labels: invalid key "${kv.key}"`)
            }
            if (kv?.value && !isValidLabelValue(kv.value)) {
              return failPatch(i, `labels: invalid value "${kv.value}"`)
            }
          }
          for (const kv of patch.annotations ?? []) {
            const key = kv?.key?.trim()
            if (kv?.key && !isValidK8sKey(kv.key)) {
              return failPatch(i, `annotations: invalid key "${kv.key}"`)
            }
            if (key && isManagedAnnotationKey(key)) {
              return failPatch(
                i,
                intl.formatMessage({ id: 'annotationManagedHint' }, { key }),
              )
            }
          }
          for (const cd of patch.cacheDirs ?? []) {
            if (!cd?.type) {
              return failPatch(i, 'cacheDirs: Please select cache type!')
            }
            if (cd.type === 'HostPath' && !cd.path?.trim()) {
              return failPatch(
                i,
                'cacheDirs: Path is required when type is HostPath!',
              )
            }
            if (cd.type === 'PVC' && !cd.name?.trim()) {
              return failPatch(
                i,
                'cacheDirs: Name is required when type is PVC!',
              )
            }
            if (
              cd.type === 'EmptyDir' &&
              cd.sizeLimit &&
              !isValidQuantity(cd.sizeLimit)
            ) {
              return failPatch(
                i,
                `cacheDirs.sizeLimit: invalid quantity "${cd.sizeLimit}"`,
              )
            }
          }
          for (const env of patch.env ?? []) {
            const name = env?.name?.trim()
            if (!name) {
              return failPatch(i, 'env: Name is required!')
            }
            if (!envVarNameRe.test(name)) {
              return failPatch(i, `env: invalid environment variable name "${name}"`)
            }
            if (env.valueType === 'configMapKeyRef') {
              if (!env.valueFrom?.configMapKeyRef?.name?.trim()) {
                return failPatch(
                  i,
                  `env[${name}]: ConfigMap name is required!`,
                )
              }
              if (!env.valueFrom?.configMapKeyRef?.key?.trim()) {
                return failPatch(i, `env[${name}]: Key is required!`)
              }
            } else if (env.valueType === 'secretKeyRef') {
              if (!env.valueFrom?.secretKeyRef?.name?.trim()) {
                return failPatch(i, `env[${name}]: Secret name is required!`)
              }
              if (!env.valueFrom?.secretKeyRef?.key?.trim()) {
                return failPatch(i, `env[${name}]: Key is required!`)
              }
            } else if (env.valueType === 'fieldRef') {
              if (!env.valueFrom?.fieldRef?.fieldPath?.trim()) {
                return failPatch(i, `env[${name}]: Field path is required!`)
              }
            }
          }
        }
        return true
      },
      serialize: serializeForm,
    }
    return () => {
      formBridgeRef.current = null
    }
  }, [
    edit,
    formBridgeRef,
    intl,
    onUpdateExpandedIndices,
    parseError,
    serializeForm,
    setError,
  ])

  const [, selectorActions] = useConfigPVCSelector()
  const [draftPVCs, setDraftPVCs] = useState<PVCWithPod[][] | undefined>()

  const selectorConfigYaml = useMemo(
    () => buildSelectorConfigYamlFromForm(config?.mountPodPatches),
    [config?.mountPodPatches],
  )

  const useSavedPVCs = !edit || selectorConfigYaml === savedSelectorYaml

  useEffect(() => {
    if (useSavedPVCs) {
      setDraftPVCs(undefined)
      return
    }
    if (!selectorConfigYaml) {
      setDraftPVCs([])
      return
    }
    setDraftPVCs(undefined)
    let cancelled = false
    const timer = window.setTimeout(() => {
      selectorActions
        .execute({
          data: {
            'config.yaml': selectorConfigYaml,
          },
        })
        .then((res) => {
          if (!cancelled) {
            setDraftPVCs(res)
          }
        })
        .catch(() => {
          // Keep draft matches empty on transient selector errors
        })
    }, 250)
    return () => {
      cancelled = true
      window.clearTimeout(timer)
    }
  }, [useSavedPVCs, selectorConfigYaml, selectorActions])

  const activePVCs = useSavedPVCs ? pvcs : draftPVCs

  const warnings = useMemo(
    () => analyzePatchConflicts(config?.mountPodPatches),
    [config?.mountPodPatches],
  )

  const warningsByPatch = useMemo(() => {
    const map = new Map<number, string[]>()
    for (const w of warnings) {
      const text = formatWarningText(w, intl)
      const list = map.get(w.patchIndex) ?? []
      list.push(text)
      map.set(w.patchIndex, list)
    }
    return map
  }, [warnings, intl])

  const handleUpdateSelector = useCallback(
    (index: number, patchFields: Partial<pvcSelector>) => {
      const form = formRef.current
      if (!form) return
      const current =
        (form.getFieldValue(['mountPodPatches', index, 'pvcSelector']) as
          | pvcSelector
          | undefined) ?? {}
      form.setFieldValue(['mountPodPatches', index, 'pvcSelector'], {
        ...current,
        ...patchFields,
      })
      onDirty()
      refreshDraftConfigNow()
    },
    [onDirty, refreshDraftConfigNow],
  )

  const handleMovePatch = useCallback(
    (from: number, to: number) => {
      listActionRef.current?.move(from, to)
      onUpdateExpandedIndices((prev) => {
        const fromExpanded = prev.has(from)
        const toExpanded = prev.has(to)
        if (fromExpanded === toExpanded) return prev
        const next = new Set(prev)
        if (toExpanded) next.add(from)
        else next.delete(from)
        if (fromExpanded) next.add(to)
        else next.delete(to)
        return next
      })
      onDirty()
      window.setTimeout(() => {
        refreshDraftConfigNow()
      }, 0)
    },
    [onDirty, onUpdateExpandedIndices, refreshDraftConfigNow],
  )

  const totalPatchesCount = config?.mountPodPatches?.length ?? 0

  const patchToolbar = (
    <div className="config-patches-toolbar">
      <div className="config-patches-toolbar-left">
        <span className="config-patches-heading">
          <FormattedMessage id="mountPodPatchesTitle" />
          {totalPatchesCount > 0 && ` (${totalPatchesCount})`}
        </span>
        <span className="config-priority-hint">
          <InfoCircleOutlined style={{ marginRight: 6 }} />
          <FormattedMessage id="patchPriorityHint" />
        </span>
      </div>
      <Button
        icon={<ExperimentOutlined />}
        onClick={() => {
          if (edit) {
            const latest = serializeForm()
            if (latest === null) return
            setPreviewYaml(latest)
          } else {
            setPreviewYaml(configData ?? '')
          }
          setPreviewOpen(true)
        }}
      >
        <FormattedMessage id="previewEffectiveConfig" />
      </Button>
    </div>
  )

  const visibleWarnings = showAllWarnings ? warnings : warnings.slice(0, 5)
  const conflictBanner = warnings.length > 0 && (
    <Alert
      type="warning"
      showIcon
      className="config-conflict-alert"
      message={
        <Space size={8}>
          <span>
            <FormattedMessage id="patchConflictTitle" /> ({warnings.length})
          </span>
          {warnings.length > 5 && (
            <Button
              type="link"
              size="small"
              style={{ padding: 0, height: 'auto' }}
              onClick={() => setShowAllWarnings((v) => !v)}
            >
              <FormattedMessage
                id={showAllWarnings ? 'collapseWarnings' : 'expandAllWarnings'}
              />
            </Button>
          )}
        </Space>
      }
      description={
        <ul className="config-conflict-list">
          {visibleWarnings.map((w, idx) => (
            <li key={idx}>{formatWarningText(w, intl)}</li>
          ))}
        </ul>
      }
    />
  )

  const renderPatchHeader = (
    index: number,
    patch?: mountPodPatch,
    matched?: PVCWithPod[],
  ) => {
    const itemWarnings = warningsByPatch.get(index)
    return (
      <Space size={8} wrap>
        <Tag color="blue" style={{ marginInlineEnd: 0, fontWeight: 600 }}>
          #{index + 1}
        </Tag>
        {PvcPop(index, activePVCs)}
        <PatchSummaryTags patch={patch} pvcs={matched} />
        {itemWarnings && itemWarnings.length > 0 && (
          <Tag
            color="warning"
            icon={<WarningOutlined />}
            title={itemWarnings.join('；')}
            style={{ marginInlineEnd: 0, cursor: 'help' }}
          >
            <FormattedMessage id="patchConflictBadge" />
          </Tag>
        )}
      </Space>
    )
  }

  return (
    <div className="config-page-content">
      {edit ? (
        <ProForm
          submitter={false}
          preserve={true}
          initialValues={baseConfig}
          onValuesChange={() => {
            onDirty()
            scheduleDraftConfigRefresh()
          }}
          formRef={formRef}
          layout="vertical"
          className="config-edit-form"
          grid={false}
          rowProps={{
            gutter: [16, 0],
          }}
        >
          <ProForm.Item name="_origin" hidden noStyle>
            <HiddenValue />
          </ProForm.Item>
          <GlobalSettingsForm />
          {patchToolbar}
          {conflictBanner}
          <ProFormList
            name="mountPodPatches"
            actionRef={listActionRef}
            copyIconProps={false}
            deleteIconProps={false}
            actionRender={(field, action) => [
              <Button
                key="copy"
                type="text"
                size="small"
                icon={<CopyOutlined />}
                title={intl.formatMessage({ id: 'copy' })}
                onClick={() => {
                  const cur = listActionRef.current?.get(field.name)
                  const cloned = cur
                    ? JSON.parse(JSON.stringify(cur))
                    : {
                        hostNetwork: 'default',
                        hostPID: 'default',
                        cleanCache: 'default',
                      }
                  action.add(cloned, field.name + 1)
                }}
              />,
              <Button
                key="delete"
                type="text"
                size="small"
                icon={<DeleteOutlined />}
                title={intl.formatMessage({ id: 'delete' })}
                onClick={() => action.remove(field.name)}
              />,
            ]}
            onAfterAdd={(_, insertIndex, count) => {
              const target =
                typeof insertIndex === 'number'
                  ? insertIndex
                  : Math.max(0, count - 1)
              onUpdateExpandedIndices((prev) => {
                const next = new Set<number>()
                prev.forEach((idx) => {
                  next.add(idx >= target ? idx + 1 : idx)
                })
                next.add(target)
                return next
              })
              onDirty()
              window.setTimeout(() => {
                refreshDraftConfigNow()
              }, 0)
            }}
            onAfterRemove={(removedIndex) => {
              const removedList = Array.isArray(removedIndex)
                ? removedIndex
                : [removedIndex]
              const removedSet = new Set(removedList)
              onUpdateExpandedIndices((prev) => {
                const next = new Set<number>()
                prev.forEach((idx) => {
                  if (removedSet.has(idx)) return
                  const shift = removedList.filter((r) => r < idx).length
                  next.add(idx - shift)
                })
                return next
              })
              onDirty()
              window.setTimeout(() => {
                refreshDraftConfigNow()
              }, 0)
            }}
            creatorRecord={{
              hostNetwork: 'default',
              hostPID: 'default',
              cleanCache: 'default',
            }}
            creatorButtonProps={{
              position: 'bottom',
              creatorButtonText: 'New',
            }}
            itemRender={({ action }, { index, record }) => {
              const totalCount =
                listActionRef.current?.getList()?.length ??
                config?.mountPodPatches?.length ??
                0
              const key = String(index)
              const items = [
                {
                  key: key,
                  label: renderPatchHeader(
                    index,
                    record,
                    activePVCs ? activePVCs[index] : undefined,
                  ),
                  children: (
                    <MountPodPatchForm
                      patch={record}
                      onUpdateSelector={(patchFields) =>
                        handleUpdateSelector(index, patchFields)
                      }
                    />
                  ),
                  extra: (
                    <div
                      className="config-patch-actions"
                      onClick={(e) => e.stopPropagation()}
                    >
                      <Button
                        type="text"
                        size="small"
                        icon={<ArrowUpOutlined />}
                        title={intl.formatMessage({ id: 'moveUp' })}
                        disabled={index === 0}
                        onClick={() => handleMovePatch(index, index - 1)}
                      />
                      <Button
                        type="text"
                        size="small"
                        icon={<ArrowDownOutlined />}
                        title={intl.formatMessage({ id: 'moveDown' })}
                        disabled={index >= totalCount - 1}
                        onClick={() => handleMovePatch(index, index + 1)}
                      />
                      {action}
                    </div>
                  ),
                  headerClass: 'patch-extra',
                },
              ]
              return (
                <Collapse
                  key={`edit-${expandedVersion}-${index}`}
                  className="config-patch-collapse"
                  destroyOnHidden
                  defaultActiveKey={expandedSnapshot.has(index) ? [key] : []}
                  onChange={(keys) =>
                    onToggleExpanded(
                      index,
                      Array.isArray(keys) ? keys.length > 0 : Boolean(keys),
                    )
                  }
                  style={{ marginBottom: 16 }}
                  items={items}
                />
              )
            }}
          ></ProFormList>
        </ProForm>
      ) : (
        <>
          <GlobalSettingsDetail config={config} />
          {patchToolbar}
          {conflictBanner}
          {config?.mountPodPatches?.map((value, index) => {
            const key = String(index)
            return (
              <Collapse
                key={`view-${expandedVersion}-${index}`}
                className="config-patch-collapse"
                destroyOnHidden
                defaultActiveKey={expandedSnapshot.has(index) ? [key] : []}
                onChange={(keys) =>
                  onToggleExpanded(
                    index,
                    Array.isArray(keys) ? keys.length > 0 : Boolean(keys),
                  )
                }
                items={[
                  {
                    key: key,
                    label: renderPatchHeader(
                      index,
                      value,
                      pvcs ? pvcs[index] : undefined,
                    ),
                    children: (
                      <MountPodPatchDetail
                        patch={value}
                        pvcs={pvcs ? pvcs[index] : []}
                      />
                    ),
                  },
                ]}
              />
            )
          })}
        </>
      )}

      <ConfigPreviewDrawer
        open={previewOpen}
        onClose={() => setPreviewOpen(false)}
        configData={previewOpen ? previewYaml : configData}
        isDraft={edit}
      />
    </div>
  )
}

export default ConfigTablePage

export const PvcPop = (index: number, pvcs?: PVCWithPod[][]) => {
  return (
    <Popover
      placement={'bottomLeft'}
      title={<FormattedMessage id="pvcMatched" />}
      content={() => {
        const list = pvcs?.[index]
        if (!list) {
          return <FormattedMessage id="allPVC" />
        }
        const limit = 50
        return (
          <>
            {list.slice(0, limit).map((pvc) => (
              <p key={pvc.PVC.metadata?.uid}>{pvc.PVC.metadata?.name}</p>
            ))}
            {list.length > limit && <p>... (+{list.length - limit})</p>}
          </>
        )
      }}
    >
      <span className="config-patch-title">
        <FormattedMessage id="patch" /> {index + 1}
      </span>
    </Popover>
  )
}
