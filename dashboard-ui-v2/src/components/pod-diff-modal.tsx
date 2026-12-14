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

import React, { useMemo } from 'react'
import { Alert, Modal, Space, Spin, Typography } from 'antd'
import ReactDiffViewerModule from 'react-diff-viewer'
import { FormattedMessage, useIntl } from 'react-intl'
import YAML from 'yaml'

import { useMountPodDiff } from '@/hooks/cm-api.ts'
import { SidecarUpgradeDiff } from '@/types/k8s.ts'

const { Text } = Typography

const ReactDiffViewer = (
  ReactDiffViewerModule as unknown as { default: typeof ReactDiffViewerModule }
).default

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
  podNamespace?: string
  podName?: string
  sidecarDiff?: SidecarUpgradeDiff
  sidecarLoading?: boolean
  isSidecar?: boolean
}

const PodDiffModal: React.FC<PodDiffModalProps> = ({
  open,
  onClose,
  title,
  podNamespace,
  podName,
  sidecarDiff,
  sidecarLoading,
  isSidecar,
}) => {
  const intl = useIntl()
  const {
    data: mountPodDiff,
    error: mountPodDiffError,
    isLoading: mountPodDiffLoading,
    isValidating: mountPodDiffValidating,
  } = useMountPodDiff(podNamespace, podName, open && !isSidecar)

  const loading = isSidecar
    ? Boolean(sidecarLoading && !sidecarDiff)
    : mountPodDiffLoading || mountPodDiffValidating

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
      }
    }

    const oldYaml = toYaml(mountPodDiff?.current)
    const newYaml = toYaml(mountPodDiff?.target)
    return {
      oldValue: oldYaml,
      newValue: newYaml,
      hasVisibleDiff: oldYaml !== newYaml,
    }
  }, [isSidecar, sidecarDiff, mountPodDiff])

  return (
    <Modal
      open={open}
      onCancel={onClose}
      footer={null}
      width="min(980px, 92vw)"
      className="pod-diff-modal"
      title={
        <Space size={8} wrap>
          <FormattedMessage id="diff" />
          {title && (
            <Text type="secondary" style={{ fontSize: 13, fontWeight: 400 }}>
              {title}
            </Text>
          )}
        </Space>
      }
    >
      {loading ? (
        <div style={{ textAlign: 'center', padding: '48px 0' }}>
          <Spin />
        </div>
      ) : !isSidecar && mountPodDiffError ? (
        <Alert
          type="error"
          showIcon
          message={
            mountPodDiffError instanceof Error
              ? mountPodDiffError.message
              : String(mountPodDiffError)
          }
        />
      ) : (
        <>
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
        </>
      )}
    </Modal>
  )
}

export default PodDiffModal
