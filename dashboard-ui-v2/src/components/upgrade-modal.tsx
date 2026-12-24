/**
 * Copyright 2024 Juicedata Inc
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

import { memo, ReactNode, useEffect, useState } from 'react'
import Editor from '@monaco-editor/react'
import { Button, Modal, Space, Tooltip } from 'antd'
import { FormattedMessage } from 'react-intl'

import PodDiffModal from '@/components/pod-diff-modal.tsx'
import { useMountPodImage, useWebsocket } from '@/hooks/use-api'
import { DiffIcon } from '@/icons'

const upgradeHelpMessage = `Click Dry Run to preview the expected upgrade diff, or click Start to upgrade Mount Pod

---
`

const binaryHelpMessage = `Click Start to upgrade binary in Mount Pod

---
`

const UpgradeModal: React.FC<{
  namespace: string
  name: string
  recreate: boolean
  children: ({ onClick }: { onClick: () => void }) => ReactNode
}> = memo(({ namespace, name, recreate, children }) => {
  const [isModalOpen, setIsModalOpen] = useState(false)
  const [isDiffOpen, setIsDiffOpen] = useState(false)
  const { data: newImage, isLoading: isLoadingImage } = useMountPodImage(
    isModalOpen,
    namespace,
    name,
  )
  const [data, setData] = useState<string>('')
  const [start, setStart] = useState(false)
  const [hasStarted, setHasStarted] = useState(false)
  const [hasSucceeded, setHasSucceeded] = useState(false)
  const redirect = (path: string) => {
    window.location.href = path
  }

  useWebsocket(
    `/api/v1/ws/pod/${namespace}/${name}/upgrade`,
    {
      queryParams: {
        recreate: recreate ? 'true' : 'false',
      },
      onClose: () => {
        setStart(false)
      },
      onMessage: async (msg) => {
        setData((prev) => prev + msg.data)
        if (msg.data.includes('POD-SUCCESS')) {
          setHasSucceeded(true)
          const regex =
            /Upgrade mount pod and recreate one: ([a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*) !/
          const match = msg.data.match(regex)

          if (match && match[1]) {
            const newPod = match[1]
            setData(
              (prev) => prev + `Redirect to the new mount pod: ${newPod}...\n`,
            )
            for (let i = 3; i > 0; i--) {
              setData((prev) => prev + `${i}...`)
              await new Promise((resolve) => setTimeout(resolve, 1000))
            }
            redirect(`/pods/${namespace}/${newPod}`)
          } else {
            console.log('New mount pod not found in pattern.')
          }
        }
      },
    },
    isModalOpen && start,
  )

  useEffect(() => {
    if (!isModalOpen || hasStarted) {
      return
    }
    const helpMessage = recreate ? upgradeHelpMessage : binaryHelpMessage
    if (isLoadingImage && !newImage) {
      setData(`Loading target image...\n\n` + helpMessage)
      return
    }
    setData(
      `Smoothly upgrade Mount Pod to ${newImage || 'latest'}\n\n` + helpMessage,
    )
  }, [recreate, isModalOpen, newImage, isLoadingImage, hasStarted])

  const showModal = () => {
    setIsModalOpen(true)
    setIsDiffOpen(false)
    setStart(false)
    setHasSucceeded(false)
    setHasStarted(false)
  }
  const handleOk = () => {
    setIsDiffOpen(false)
    setIsModalOpen(false)
  }
  const handleCancel = () => {
    setIsDiffOpen(false)
    setIsModalOpen(false)
  }

  return (
    <>
      {children({ onClick: showModal })}
      {isModalOpen ? (
        <>
          <Modal
            title={`Upgrade: ${namespace}/${name}`}
            open={isModalOpen}
            footer={() => (
              <div style={{ textAlign: 'start' }}>
                <Space>
                  {recreate ? (
                    <Tooltip
                      title={<FormattedMessage id="upgradeDryRunHint" />}
                    >
                      <Button
                        onClick={() => setIsDiffOpen(true)}
                        disabled={start || hasSucceeded || !namespace || !name}
                        icon={<DiffIcon />}
                      >
                        <FormattedMessage id="dryRun" />
                      </Button>
                    </Tooltip>
                  ) : null}
                  <Button
                    onClick={() => {
                      setIsDiffOpen(false)
                      setHasStarted(true)
                      setStart(true)
                    }}
                    disabled={start || hasSucceeded || (isLoadingImage && !newImage)}
                    loading={isLoadingImage && !newImage}
                    type="primary"
                  >
                    <FormattedMessage id="start" />
                  </Button>
                </Space>
              </div>
            )}
            onOk={handleOk}
            onCancel={handleCancel}
          >
            <Editor
              language="shell"
              options={{
                wordWrap: 'on',
                readOnly: true,
                theme: 'vs-light', // TODO dark mode
                scrollBeyondLastLine: false,
              }}
              value={data}
            />
          </Modal>
          {recreate ? (
            <PodDiffModal
              open={isDiffOpen}
              onClose={() => setIsDiffOpen(false)}
              title={`${namespace}/${name}`}
              podNamespace={namespace}
              podName={name}
            />
          ) : null}
        </>
      ) : null}
    </>
  )
})

export default UpgradeModal
