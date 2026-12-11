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

import React, { useMemo, useState } from 'react'
import { Alert, Modal, Space, Switch, Typography } from 'antd'
import ReactDiffViewerModule from 'react-diff-viewer'
import { FormattedMessage, useIntl } from 'react-intl'
import YAML from 'yaml'

import { Setting, SidecarUpgradeDiff } from '@/types/k8s.ts'

const { Text } = Typography

const ReactDiffViewer = (
  ReactDiffViewerModule as unknown as { default: typeof ReactDiffViewerModule }
).default

function isMeaningful(val: unknown): boolean {
  if (val === undefined || val === null || val === '') return false
  if (Array.isArray(val)) return val.length > 0
  if (typeof val === 'object') return Object.keys(val as object).length > 0
  return true
}

function extractCompactSetting(setting?: Setting): Record<string, unknown> {
  if (!setting) return {}
  const raw = setting as unknown as Record<string, unknown>
  const attr = (raw.Attr ?? {}) as Record<string, unknown>
  const out: Record<string, unknown> = {}

  const pick = (key: string, val: unknown) => {
    if (isMeaningful(val)) {
      out[key] = val
    }
  }

  pick('image', attr.Image)
  pick('imagePullPolicy', attr.imagePullPolicy)
  pick('resources', attr.Resources)
  pick('mountOptions', raw.Options)
  pick('env', attr.env)
  pick('labels', attr.labels)
  pick('annotations', attr.annotations)
  pick('cacheDirs', isMeaningful(attr.cacheDirs) ? attr.cacheDirs : raw.CacheDirs)
  if (attr.HostNetwork) out.hostNetwork = true
  if (attr.HostPID) out.hostPID = true
  pick('dnsPolicy', attr.DNSPolicy)
  pick('dnsConfig', attr.DNSConfig)
  pick('terminationGracePeriodSeconds', attr.terminationGracePeriodSeconds)
  pick('livenessProbe', attr.livenessProbe)
  pick('readinessProbe', attr.readinessProbe)
  pick('startupProbe', attr.startupProbe)
  pick('lifecycle', attr.lifecycle)
  pick('volumes', attr.volumes)
  pick('volumeMounts', attr.volumeMounts)
  pick('volumeDevices', attr.volumeDevices)
  pick('initContainers', attr.initContainers)
  pick('deletedDelay', raw.deleted_delay)
  if (raw.clean_cache) out.cleanCache = true
  pick('envs', raw.envs_map)
  pick('configs', raw.configs_map)

  return out
}

function toYaml(value: unknown): string {
  if (
    value === undefined ||
    value === null ||
    (typeof value === 'object' &&
      !Array.isArray(value) &&
      Object.keys(value as object).length === 0)
  ) {
    return ''
  }
  return YAML.stringify(value)
}

export type PodDiffModalProps = {
  open: boolean
  onClose: () => void
  title?: string
  oldSetting?: Setting
  newSetting?: Setting
  sidecarDiff?: SidecarUpgradeDiff
  isSidecar?: boolean
}

const PodDiffModal: React.FC<PodDiffModalProps> = ({
  open,
  onClose,
  title,
  oldSetting,
  newSetting,
  sidecarDiff,
  isSidecar,
}) => {
  const intl = useIntl()
  const [showFull, setShowFull] = useState(false)

  const diffData = useMemo(() => {
    if (isSidecar) {
      const oldYaml = toYaml({
        image: sidecarDiff?.currentImage || '-',
        mountArgs: sidecarDiff?.currentMountArgs || [],
      })
      const newYaml = toYaml({
        image: sidecarDiff?.targetImage || '-',
        mountArgs: sidecarDiff?.targetMountArgs || [],
      })
      return {
        oldValue: oldYaml,
        newValue: newYaml,
        hasVisibleDiff: oldYaml !== newYaml,
        onlyInternalDiff: false,
      }
    }

    const oldCompact = toYaml(extractCompactSetting(oldSetting))
    const newCompact = toYaml(extractCompactSetting(newSetting))
    const oldFull = toYaml(oldSetting)
    const newFull = toYaml(newSetting)

    const compactHasDiff = oldCompact !== newCompact
    const fullHasDiff = oldFull !== newFull

    if (showFull || (!compactHasDiff && fullHasDiff)) {
      return {
        oldValue: oldFull,
        newValue: newFull,
        hasVisibleDiff: fullHasDiff,
        onlyInternalDiff: !compactHasDiff && fullHasDiff,
      }
    }
    return {
      oldValue: oldCompact,
      newValue: newCompact,
      hasVisibleDiff: compactHasDiff,
      onlyInternalDiff: false,
    }
  }, [isSidecar, sidecarDiff, oldSetting, newSetting, showFull])

  return (
    <Modal
      open={open}
      onCancel={onClose}
      footer={null}
      width="min(980px, 92vw)"
      className="pod-diff-modal"
      title={
        <div className="pod-diff-modal-header">
          <Space size={8} wrap>
            <FormattedMessage id="diff" />
            {title && (
              <Text type="secondary" style={{ fontSize: 13, fontWeight: 400 }}>
                {title}
              </Text>
            )}
          </Space>
          {!isSidecar && (
            <Space size={6} style={{ marginRight: 28 }}>
              <Text type="secondary" style={{ fontSize: 12, fontWeight: 400 }}>
                <FormattedMessage id="showFullDiffSetting" />
              </Text>
              <Switch
                size="small"
                checked={showFull || diffData.onlyInternalDiff}
                disabled={diffData.onlyInternalDiff}
                onChange={setShowFull}
              />
            </Space>
          )}
        </div>
      }
    >
      {!diffData.hasVisibleDiff && (
        <Alert
          type="info"
          showIcon
          style={{ marginBottom: 12 }}
          message={<FormattedMessage id="diffNoVisibleChanges" />}
        />
      )}
      <div className="pod-diff-modal-body">
        <ReactDiffViewer
          oldValue={diffData.oldValue}
          newValue={diffData.newValue}
          splitView={true}
          showDiffOnly={diffData.hasVisibleDiff}
          leftTitle={intl.formatMessage({ id: 'diffCurrentConfig' })}
          rightTitle={intl.formatMessage({ id: 'diffTargetConfig' })}
        />
      </div>
    </Modal>
  )
}

export default PodDiffModal
