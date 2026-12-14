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

import React, { useEffect, useMemo, useState } from 'react'
import { Button, Modal } from 'antd'
import { ConfigMap } from 'kubernetes-types/core/v1'
import ReactDiffViewerModule from 'react-diff-viewer'
import { FormattedMessage } from 'react-intl'
import YAML, { YAMLParseError } from 'yaml'

import PVCWithSelector from '@/components/config/pvc-with-selector.tsx'
import { useConfigPVCSelector, useUpdateConfig } from '@/hooks/cm-api.ts'
import { OriginConfig, PVCWithPod } from '@/types/k8s.ts'

const ReactDiffViewer = (
  ReactDiffViewerModule as unknown as { default: typeof ReactDiffViewerModule }
).default

const stringifyYaml = (value: unknown): string => {
  if (
    value === undefined ||
    value === null ||
    (typeof value === 'object' &&
      !Array.isArray(value) &&
      Object.keys(value as Record<string, unknown>).length === 0)
  ) {
    return ''
  }
  return YAML.stringify(value, { sortMapEntries: true })
}

const extractGlobalConfig = (cfg?: OriginConfig) => {
  if (!cfg) return {}
  const rest = { ...cfg }
  delete rest.mountPodPatch
  return rest
}

// Aggregate PVCs affected by newly added or modified mountPodPatch rules
// (or all PVCs when global settings or a global patch rule changed).
const computeAffectedPVCs = (
  oldConfig: OriginConfig | undefined,
  newConfig: OriginConfig | undefined,
  pvcs: PVCWithPod[][],
): { show: boolean; pvcs?: PVCWithPod[] } => {
  const globalChanged =
    stringifyYaml(extractGlobalConfig(oldConfig)) !==
    stringifyYaml(extractGlobalConfig(newConfig))
  if (globalChanged) {
    return { show: true, pvcs: undefined }
  }

  const oldPatches = oldConfig?.mountPodPatch ?? []
  const newPatches = newConfig?.mountPodPatch ?? []
  const oldSet = new Set(oldPatches.map((p) => stringifyYaml(p)))

  const changedIndices: number[] = []
  for (let idx = 0; idx < newPatches.length; idx++) {
    if (!oldSet.has(stringifyYaml(newPatches[idx]))) {
      changedIndices.push(idx)
    }
  }
  if (changedIndices.length === 0 || pvcs.length === 0) {
    return { show: false }
  }

  const seen = new Set<string>()
  const merged: PVCWithPod[] = []
  for (const idx of changedIndices) {
    if (idx >= pvcs.length) continue
    const matched = pvcs[idx]
    if (!matched) {
      // null/undefined from backend means this rule matches all PVCs.
      return { show: true, pvcs: undefined }
    }
    for (const item of matched) {
      const key =
        item.PVC?.metadata?.uid ||
        `${item.PVC?.metadata?.namespace}/${item.PVC?.metadata?.name}`
      if (!seen.has(key)) {
        seen.add(key)
        merged.push(item)
      }
    }
  }
  if (merged.length === 0) {
    return { show: false }
  }
  return { show: true, pvcs: merged }
}

const ConfigUpdateConfirmModal: React.FC<{
  modalOpen: boolean
  onOk: () => void
  onCancel: () => void
  setError: (message: string) => void
  data?: ConfigMap
  configData: string
}> = (props) => {
  const { modalOpen, onOk, onCancel, setError, data, configData } = props
  const [state, actions] = useUpdateConfig()

  const [, selectorActions] = useConfigPVCSelector()
  const [pvcs, setPVCs] = useState<PVCWithPod[][]>([])

  const [oldConfig, setOldConfig] = useState<OriginConfig>()
  const [newConfig, setNewConfig] = useState<OriginConfig>()

  useEffect(() => {
    if (!modalOpen) {
      return
    }
    let cancelled = false
    setPVCs([])
    try {
      setOldConfig(
        (YAML.parse(data?.data?.['config.yaml'] || '') || {}) as OriginConfig,
      )
      setNewConfig((YAML.parse(configData || '') || {}) as OriginConfig)
      selectorActions
        .execute({
          data: {
            'config.yaml': configData || '',
          },
        })
        .then((matched: PVCWithPod[][]) => {
          if (!cancelled) {
            setPVCs(matched)
          }
        })
        .catch((error) => {
          if (!cancelled) {
            setError(error.toString())
          }
        })
    } catch (e) {
      setError((e as YAMLParseError).message)
    }
    return () => {
      cancelled = true
    }
  }, [modalOpen, data, setError, configData, selectorActions])

  const handleSave = () => {
    try {
      YAML.stringify((YAML.parse(configData || '') || {}) as OriginConfig)
      actions
        .execute({
          ...data,
          data: {
            'config.yaml': configData || '',
          },
        })
        .then(() => {
          onOk()
        })
        .catch((error) => {
          setError(error.toString())
        })
    } catch (e) {
      setError((e as YAMLParseError).message)
    }
  }

  const oldYaml = useMemo(() => stringifyYaml(oldConfig), [oldConfig])
  const newYaml = useMemo(() => stringifyYaml(newConfig), [newConfig])

  const affectedPVCs = useMemo(
    () => computeAffectedPVCs(oldConfig, newConfig, pvcs),
    [oldConfig, newConfig, pvcs],
  )

  return (
    <Modal
      title={<FormattedMessage id="configUpdateConfirm" />}
      open={modalOpen}
      onOk={onOk}
      onCancel={onCancel}
      width="min(980px, 92vw)"
      className="config-update-modal"
      footer={() => (
        <>
          <Button type="default" key="back" onClick={onCancel}>
            <FormattedMessage id="backToUpdate" />
          </Button>
          <Button
            type="primary"
            key="save"
            loading={state.status === 'loading'}
            onClick={handleSave}
          >
            <FormattedMessage id="save" />
          </Button>
        </>
      )}
    >
      <div className="config-update-diff-body">
        <ReactDiffViewer
          oldValue={oldYaml}
          newValue={newYaml}
          splitView={true}
          disableWordDiff={true}
          showDiffOnly={oldYaml !== newYaml}
          extraLinesSurroundingDiff={3}
        />
      </div>
      {affectedPVCs.show && <PVCWithSelector pvcs={affectedPVCs.pvcs} />}
    </Modal>
  )
}

export default ConfigUpdateConfirmModal
