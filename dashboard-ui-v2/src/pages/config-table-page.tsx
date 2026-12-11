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
import { Alert, Button, Collapse, Popover, Space, Tag, Tooltip } from 'antd'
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
  mountPodPatch,
  pvcSelector,
  ToConfig,
  ToOriginConfig,
} from '@/types/config.ts'
import { OriginConfig, PVCWithPod } from '@/types/k8s.ts'
import {
  analyzePatchConflicts,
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

const ConfigTablePage: React.FC<{
  configData?: string
  setConfigData: (configData: string) => void
  setUpdate: (updated: boolean) => void
  pvcs?: PVCWithPod[][]
  edit: boolean
  setError: (message: string) => void
}> = (props) => {
  const { configData, setConfigData, setUpdate, pvcs, edit, setError } = props
  const intl = useIntl()
  const [config, setConfig] = useState<Config>()
  const [previewOpen, setPreviewOpen] = useState(false)
  const formRef = useRef<ProFormInstance>()
  const listActionRef = useRef<FormListActionType>()
  const formConfigDataRef = useRef<string>()
  const [, selectorActions] = useConfigPVCSelector()
  const [draftPVCs, setDraftPVCs] = useState<PVCWithPod[][] | undefined>()
  const initialDraftSigRef = useRef<string | null>(null)

  const selectorConfigYaml = useMemo(() => {
    const patches = config?.mountPodPatches
    if (!patches || patches.length === 0) return ''
    const origin = ToOriginConfig({ mountPodPatches: patches })
    const minimalPatches = (origin.mountPodPatch ?? []).map((p) =>
      p.pvcSelector ? { pvcSelector: p.pvcSelector } : {},
    )
    return YAML.stringify({ mountPodPatch: minimalPatches })
  }, [config?.mountPodPatches])

  useEffect(() => {
    if (!edit) {
      initialDraftSigRef.current = null
      setDraftPVCs(undefined)
      return
    }
    if (initialDraftSigRef.current === null) {
      initialDraftSigRef.current = selectorConfigYaml
      setDraftPVCs(pvcs)
      return
    }
    if (selectorConfigYaml === initialDraftSigRef.current && pvcs) {
      setDraftPVCs(pvcs)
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
  }, [edit, selectorConfigYaml, pvcs, selectorActions])

  const activePVCs = edit ? draftPVCs : pvcs

  const syncValuesToYaml = useCallback(
    (allValues: Config) => {
      const oc = ToOriginConfig(allValues)
      try {
        const ocs = Object.keys(oc).length > 0 ? YAML.stringify(oc) : ''
        if (ocs === formConfigDataRef.current) return
        formConfigDataRef.current = ocs
        setConfigData(ocs)
        setUpdate(true)
      } catch (e) {
        setError((e as YAMLParseError).message)
      }
    },
    [setConfigData, setError, setUpdate],
  )

  const syncCurrentForm = useCallback(() => {
    const allValues = formRef.current?.getFieldsValue(true) as
      | Config
      | undefined
    if (allValues) {
      syncValuesToYaml(allValues)
    }
  }, [syncValuesToYaml])

  useEffect(() => {
    const raw = configData ?? ''
    if (raw.trim() === '') {
      const empty = ToConfig({})
      setConfig(empty)
      if (formConfigDataRef.current === configData) {
        formConfigDataRef.current = undefined
      } else {
        formRef?.current?.resetFields()
        formRef?.current?.setFieldsValue(empty)
      }
      return
    }
    try {
      const oc = (YAML.parse(raw) || {}) as OriginConfig
      const c = ToConfig(oc)
      setConfig(c)
      if (formConfigDataRef.current === configData) {
        formConfigDataRef.current = undefined
      } else {
        formRef?.current?.resetFields()
        formRef?.current?.setFieldsValue(c)
      }
    } catch (e) {
      setError((e as YAMLParseError).message)
    }
  }, [setError, configData, edit])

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
      syncCurrentForm()
    },
    [syncCurrentForm],
  )

  const handleMovePatch = useCallback(
    (from: number, to: number) => {
      listActionRef.current?.move(from, to)
      window.setTimeout(() => {
        syncCurrentForm()
      }, 0)
    },
    [syncCurrentForm],
  )

  const patchToolbar = (
    <div className="config-patches-toolbar">
      <div className="config-patches-toolbar-left">
        <span className="config-patches-heading">
          <FormattedMessage id="mountPodPatchesTitle" />
        </span>
        <span className="config-priority-hint">
          <InfoCircleOutlined style={{ marginRight: 6 }} />
          <FormattedMessage id="patchPriorityHint" />
        </span>
      </div>
      <Button
        icon={<ExperimentOutlined />}
        onClick={() => setPreviewOpen(true)}
      >
        <FormattedMessage id="previewEffectiveConfig" />
      </Button>
    </div>
  )

  const conflictBanner = warnings.length > 0 && (
    <Alert
      type="warning"
      showIcon
      className="config-conflict-alert"
      message={<FormattedMessage id="patchConflictTitle" />}
      description={
        <ul className="config-conflict-list">
          {warnings.map((w, idx) => (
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
          <Tooltip title={itemWarnings.join('；')}>
            <Tag
              color="warning"
              icon={<WarningOutlined />}
              style={{ marginInlineEnd: 0 }}
            >
              <FormattedMessage id="patchConflictBadge" />
            </Tag>
          </Tooltip>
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
          onValuesChange={(_, allValues) => {
            const fullValues =
              (formRef.current?.getFieldsValue(true) as Config | undefined) ??
              allValues
            syncValuesToYaml(fullValues)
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
            creatorRecord={{
              hostNetwork: 'default',
              hostPID: 'default',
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
              const key = 'Form' + index
              const items = [
                {
                  key: key,
                  forceRender: true,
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
                      <Tooltip title={<FormattedMessage id="moveUp" />}>
                        <Button
                          type="text"
                          size="small"
                          icon={<ArrowUpOutlined />}
                          disabled={index === 0}
                          onClick={() => handleMovePatch(index, index - 1)}
                        />
                      </Tooltip>
                      <Tooltip title={<FormattedMessage id="moveDown" />}>
                        <Button
                          type="text"
                          size="small"
                          icon={<ArrowDownOutlined />}
                          disabled={index >= totalCount - 1}
                          onClick={() => handleMovePatch(index, index + 1)}
                        />
                      </Tooltip>
                      {action}
                    </div>
                  ),
                  headerClass: 'patch-extra',
                },
              ]
              return (
                <Collapse
                  className="config-patch-collapse"
                  defaultActiveKey={index === 0 ? [key] : []}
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
          {config?.mountPodPatches?.map((value, index) => (
            <Collapse
              key={index}
              className="config-patch-collapse"
              defaultActiveKey={[index]}
              items={[
                {
                  key: index,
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
          ))}
        </>
      )}

      <ConfigPreviewDrawer
        open={previewOpen}
        onClose={() => setPreviewOpen(false)}
        configData={configData}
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
      content={
        <>
          {pvcs && pvcs[index] ? (
            pvcs[index].map((pvc) => (
              <p key={pvc.PVC.metadata?.uid}>{pvc.PVC.metadata?.name}</p>
            ))
          ) : (
            <FormattedMessage id="allPVC" />
          )}
        </>
      }
    >
      <span className="config-patch-title">
        <FormattedMessage id="patch" /> {index + 1}
      </span>
    </Popover>
  )
}
