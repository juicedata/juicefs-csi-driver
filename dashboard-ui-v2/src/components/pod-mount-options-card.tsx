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

import React, { useMemo, useState } from 'react'
import { EditOutlined } from '@ant-design/icons'
import { ProCard } from '@ant-design/pro-components'
import { Button, Modal, Typography } from 'antd'
import { FormattedMessage, useIntl } from 'react-intl'

import MountOptionsTab from './mount-options-tab'
import { Pod } from '@/types/k8s'
import { isCacheGroupWorkerPod, isCEImage, isMountPod } from '@/utils'

const CODE_FONT =
  "ui-monospace, SFMono-Regular, 'SF Mono', Menlo, Consolas, 'Liberation Mono', monospace"

function extractFirstShellToken(rest: string): string {
  const trimmed = rest.trim()
  if (trimmed.startsWith("$'")) {
    let out = ''
    for (let i = 2; i < trimmed.length; i++) {
      if (trimmed[i] === '\\' && i + 1 < trimmed.length) {
        out += trimmed[i + 1]
        i++
        continue
      }
      if (trimmed[i] === "'") {
        return out
      }
      out += trimmed[i]
    }
    return out
  }
  if (trimmed.startsWith("'") || trimmed.startsWith('"')) {
    const quote = trimmed[0]
    const end = trimmed.indexOf(quote, 1)
    return end >= 0 ? trimmed.slice(1, end) : trimmed.slice(1)
  }
  const firstPart = trimmed.split(/\s+/)[0] ?? ''
  return firstPart.replace(/\\\(/g, '(').replace(/\\\)/g, ')')
}

function normalizeOptions(rawList: string[]): string[] {
  const cleaned = rawList.map((s) => s.trim()).filter((s) => s !== '')
  const lastIdx = new Map<string, number>()
  cleaned.forEach((opt, idx) => {
    const eq = opt.indexOf('=')
    const key = eq >= 0 ? opt.slice(0, eq).trim() : opt
    lastIdx.set(key, idx)
  })
  return cleaned.filter((opt, idx) => {
    const eq = opt.indexOf('=')
    const key = eq >= 0 ? opt.slice(0, eq).trim() : opt
    return lastIdx.get(key) === idx
  })
}

function extractPodConfiguredMountOptions(pod: Pod): string[] {
  if (
    isCacheGroupWorkerPod(pod) &&
    pod.metadata?.annotations?.['juicefs.io/worker-template'] === 'v2'
  ) {
    const raw = pod.metadata?.annotations?.['juicefs.io/worker-mount-opts'] ?? ''
    return normalizeOptions(raw.split(','))
  }

  const cmd = pod.spec?.containers?.[0]?.command
  const script = cmd?.[cmd.length - 1] ?? ''
  const lines = script
    .split('\n')
    .map((l) => l.trim())
    .filter((l) => l !== '')
  const lastLine = lines[lines.length - 1] ?? ''
  const idx = lastLine.indexOf(' -o ')
  if (idx < 0) {
    return []
  }
  const unquoted = extractFirstShellToken(lastLine.slice(idx + 4))
  return normalizeOptions(unquoted.split(','))
}

const PodMountOptionsCard: React.FC<{
  pod: Pod
}> = ({ pod }) => {
  const intl = useIntl()
  const [isModalOpen, setIsModalOpen] = useState(false)

  const eligiblePod = isMountPod(pod) || isCacheGroupWorkerPod(pod)
  const options = useMemo(
    () => (eligiblePod ? extractPodConfiguredMountOptions(pod) : []),
    [eligiblePod, pod],
  )

  if (!eligiblePod) {
    return null
  }

  const namespace = pod.metadata?.namespace ?? ''
  const name = pod.metadata?.name ?? ''
  const containerName = pod.spec?.containers?.[0]?.name ?? 'jfs-mount'
  const image =
    pod.status?.containerStatuses?.[0]?.image ||
    pod.spec?.containers?.[0]?.image ||
    ''
  // Only explicit CE tags are excluded here; custom-tagged images are left to
  // the backend, which reports whether smooth tuning is supported and why not.
  const canAdjust = Boolean(namespace && name && !isCEImage(image))

  return (
    <>
      <ProCard
        title={<FormattedMessage id="mountOptions" />}
        extra={
          canAdjust ? (
            <Button
              icon={<EditOutlined />}
              onClick={() => setIsModalOpen(true)}
            >
              <FormattedMessage id="tempAdjustMountOptionsBtn" />
            </Button>
          ) : null
        }
      >
        {options.length > 0 ? (
          <div
            style={{
              display: 'flex',
              alignItems: 'center',
              justifyContent: 'space-between',
              gap: 12,
              padding: '10px 14px',
              borderRadius: 6,
              background: '#f8fafc',
              border: '1px solid #eef1f6',
            }}
          >
            <div
              style={{
                fontFamily: CODE_FONT,
                fontSize: 13,
                fontWeight: 400,
                lineHeight: '22px',
                color: '#1e293b',
                overflowWrap: 'anywhere',
              }}
            >
              {options.join(', ')}
            </div>
            <Typography.Text
              copyable={{ text: options.join(',') }}
              style={{ flexShrink: 0, margin: 0 }}
            />
          </div>
        ) : (
          '-'
        )}
      </ProCard>

      {isModalOpen ? (
        <Modal
          title={`${intl.formatMessage({ id: 'debugTabMountOptions' })}: ${namespace}/${name}`}
          open={isModalOpen}
          footer={null}
          onCancel={() => setIsModalOpen(false)}
          styles={{
            body: {
              height: 'calc(100vh - 88px)',
              display: 'flex',
              flexDirection: 'column',
              overflow: 'hidden',
            },
          }}
        >
          <MountOptionsTab
            namespace={namespace}
            name={name}
            container={containerName}
            active={isModalOpen}
          />
        </Modal>
      ) : null}
    </>
  )
}

export default PodMountOptionsCard
