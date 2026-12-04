/*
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

import React, { useEffect, useState } from 'react'
import { ProCard } from '@ant-design/pro-components'
import {
  AutoComplete,
  Button,
  Checkbox,
  Input,
  InputNumber,
  List,
  Modal,
  Select,
  Space,
  Spin,
  Tooltip,
} from 'antd'
import { FormattedMessage } from 'react-intl'
import { useNavigate } from 'react-router-dom'

import PodToUpgradeTable from '@/components/pod-to-upgrade-table.tsx'
import {
  CreateUpgradeJobRequest,
  useCreateUpgradeJob,
  useSidecarUpgradeTargets,
} from '@/hooks/job-api.ts'
import { usePVCsBasicInfo, usePVCsWithUniqueId } from '@/hooks/pv-api.ts'
import { useNodes } from '@/hooks/use-api.ts'
import { PodDiffConfig, PVCBasicInfo } from '@/types/k8s.ts'

const BatchUpgradeModal: React.FC<{
  modalOpen: boolean
  onOk: () => void
  onCancel: () => void
}> = (props) => {
  const { modalOpen, onOk, onCancel } = props

  const [selectedPVCName, setSelectedPVCName] = useState('')
  const { data: selectedPVC } = usePVCsWithUniqueId(selectedPVCName)
  const [uniqueId, setUniqueId] = useState('')
  const { data: pvcs, isValidating: pvcsLoading } = usePVCsBasicInfo()

  const [targetKind, setTargetKind] = useState<'mountPod' | 'sidecar'>(
    'mountPod',
  )
  const [sidecarNamespace, setSidecarNamespace] = useState('')
  const [selectedNode, setSelectedNode] = useState('')
  const { data: nodes, isValidating: nodesLoading } = useNodes()
  const [allNodes, setAllNodes] = useState([``])
  const { data: sidecarTargets, isLoading: sidecarTargetsLoading } =
    useSidecarUpgradeTargets(sidecarNamespace)

  const [worker, setWorker] = useState(1)
  const [ignoreError, setIgnoreError] = useState(false)
  const [force, setForce] = useState(false)
  const [newJobName, setNewJobName] = useState(genNewJobName())
  const [diffPods, setDiffPods] = useState<PodDiffConfig[]>([])
  const [sidecarPage, setSidecarPage] = useState({
    current: 1,
    pageSize: 10,
  })

  const [, actions] = useCreateUpgradeJob()
  const navigate = useNavigate()

  const resetState = () => {
    setWorker(1)
    setIgnoreError(false)
    setForce(false)
    setSelectedNode('')
    setSelectedPVCName('')
    setSidecarNamespace('')
    setTargetKind('mountPod')
    setSidecarPage({ current: 1, pageSize: 10 })
  }

  const handleStartClick = () => {
    const request: CreateUpgradeJobRequest = {
      jobName: targetKind === 'sidecar' ? undefined : newJobName,
      targetKind,
      upgradeMethod: targetKind === 'sidecar' ? 'binary' : 'recreate',
      namespace: targetKind === 'sidecar' ? sidecarNamespace : undefined,
      nodeName: targetKind === 'sidecar' ? '' : selectedNode,
      uniqueId: targetKind === 'sidecar' ? '' : uniqueId,
      worker,
      ignoreError,
    }
    resetState()
    actions
      .execute(request)
      .then((response) => {
        onOk()
        navigate(`/jobs/${response.jobName}`)
      })
  }
  const handleCancel = () => {
    resetState()
    onCancel()
  }

  const nodeOptions = allNodes.map((item) => ({ value: item }))

  useEffect(() => {
    // keep uniqueId in sync with the typed PVC selection; reset it when the
    // typed text no longer matches the resolved PVC to avoid upgrading all
    // PVCs with a stale uniqueId
    const resolved = selectedPVC?.PVC
      ? `${selectedPVC.PVC.metadata?.namespace}/${selectedPVC.PVC.metadata?.name}`
      : ''
    setUniqueId(resolved === selectedPVCName ? selectedPVC?.UniqueId || '' : '')
  }, [selectedPVC, selectedPVCName])

  useEffect(() => {
    if (targetKind === 'sidecar') {
      setSelectedPVCName('')
      setUniqueId('')
      setDiffPods([])
      setSidecarPage((prev) => ({ ...prev, current: 1 }))
    }
  }, [targetKind])

  useEffect(() => {
    setSidecarPage((prev) => ({ ...prev, current: 1 }))
  }, [sidecarNamespace])

  useEffect(() => {
    setAllNodes([
      'All Nodes',
      ...(nodes?.map((node) => node.metadata?.name || '') || []),
    ])
  }, [nodes])

  const pvcResolved = selectedPVCName.trim() === '' || uniqueId !== ''
  const canStart =
    targetKind === 'sidecar'
      ? sidecarNamespace.trim() !== '' && ((sidecarTargets?.total || 0) > 0 || force)
      : pvcResolved && (diffPods.length > 0 || force)

  return (
    <>
      <Modal
        title={<FormattedMessage id="createUpgradeJob" />}
        onOk={handleStartClick}
        onCancel={handleCancel}
        className="batch-upgrade-modal"
        open={modalOpen}
        footer={() => (
          <Space>
            <Checkbox checked={force} onChange={(e) => setForce(e.target.checked)}>
              <Tooltip title={<FormattedMessage id="forceUpgradeHint" />}>
                <FormattedMessage id="forceUpgrade" />
              </Tooltip>
            </Checkbox>
            <Button
              disabled={!canStart}
              type="primary"
              key="start"
              onClick={handleStartClick}
            >
              <FormattedMessage id="start" />
            </Button>
          </Space>
        )}
      >
        <ProCard>
          <Space size="large" style={{ width: '100%' }}>
            <Select
              value={targetKind}
              style={{ width: 180 }}
              options={[
                { value: 'mountPod', label: <FormattedMessage id="mountPod" /> },
                { value: 'sidecar', label: <FormattedMessage id="sidecar" /> },
              ]}
              onChange={(value) => setTargetKind(value)}
            />
            {targetKind === 'sidecar' ? (
              <>
                <Input
                  addonBefore={<FormattedMessage id="namespace" />}
                  value={sidecarNamespace}
                  placeholder="default"
                  onChange={(e) => setSidecarNamespace(e.target.value)}
                  style={{ width: 280 }}
                />
                <InputNumber
                  key="parallel num"
                  style={{ width: '180px' }}
                  min={1}
                  max={50}
                  value={worker}
                  addonBefore={<FormattedMessage id="parallelNum" />}
                  onChange={(v) => {
                    setWorker(v || 1)
                  }}
                />
                <Checkbox
                  key="ignore error sidecar"
                  checked={ignoreError}
                  onChange={(e) => setIgnoreError(e.target.checked)}
                >
                  <FormattedMessage id="ignoreError" />
                </Checkbox>
              </>
            ) : (
              <>
                <Input
                  addonBefore={<FormattedMessage id="jobName" />}
                  defaultValue={newJobName}
                  onChange={(v) => {
                    setNewJobName(v.target.value)
                  }}
                />
                <AutoComplete
                  key="select pvc"
                  style={{ width: 200 }}
                  value={selectedPVCName}
                  options={getAllPVCs(pvcs?.pvcs || [])}
                  filterOption={(inputValue, option) =>
                    option!.value
                      .toUpperCase()
                      .indexOf(inputValue.toUpperCase()) !== -1
                  }
                  notFoundContent={pvcsLoading ? null : undefined}
                  popupRender={(menu) => (
                    <>
                      {pvcsLoading && (
                        <div style={{ padding: 8, textAlign: 'center' }}>
                          <Spin size="small" />
                        </div>
                      )}
                      {menu}
                    </>
                  )}
                  placeholder={<FormattedMessage id="selectPVC" />}
                  onChange={(value) => setSelectedPVCName(value || '')}
                />
                <AutoComplete
                  key="select node"
                  style={{ width: 200 }}
                  value={selectedNode}
                  options={nodeOptions}
                  filterOption={(inputValue, option) =>
                    (String(option?.value || ''))
                      .toUpperCase()
                      .indexOf(inputValue.toUpperCase()) !== -1
                  }
                  notFoundContent={nodesLoading ? null : undefined}
                  popupRender={(menu) => (
                    <>
                      {nodesLoading && (
                        <div style={{ padding: 8, textAlign: 'center' }}>
                          <Spin size="small" />
                        </div>
                      )}
                      {menu}
                    </>
                  )}
                  placeholder="All Nodes"
                  onChange={(value) => setSelectedNode(value || '')}
                />
                <Checkbox
                  key="ignore error"
                  checked={ignoreError}
                  onChange={(e) => setIgnoreError(e.target.checked)}
                >
                  <FormattedMessage id="ignoreError" />
                </Checkbox>
                <InputNumber
                  key="parallel num"
                  style={{ width: '180px' }}
                  min={1}
                  max={50}
                  value={worker}
                  addonBefore={<FormattedMessage id="parallelNum" />}
                  onChange={(v) => {
                    setWorker(v || 1)
                  }}
                ></InputNumber>
              </>
            )}
          </Space>

          {targetKind === 'mountPod' ? (
            <PodToUpgradeTable
              nodeName={selectedNode}
              uniqueId={uniqueId}
              setDiffPods={setDiffPods}
            />
          ) : (
            <div style={{ marginTop: 16 }}>
              {sidecarNamespace.trim() === '' ? (
                <FormattedMessage id="sidecarUpgradeHint" />
              ) : sidecarTargetsLoading ? (
                <div>Loading...</div>
              ) : (sidecarTargets?.total || 0) > 0 ? (
                <List
                  size="small"
                  bordered
                  dataSource={sidecarTargets?.targets || []}
                  pagination={
                    (sidecarTargets?.total || 0) > sidecarPage.pageSize
                      ? {
                          current: sidecarPage.current,
                          pageSize: sidecarPage.pageSize,
                          total: sidecarTargets?.total || 0,
                          onChange: (page, pageSize) =>
                            setSidecarPage({
                              current: page,
                              pageSize,
                            }),
                          showSizeChanger: true,
                        }
                      : false
                  }
                  renderItem={(item) => (
                    <List.Item>
                      <List.Item.Meta
                        title={`${item.namespace}/${item.name}${
                          item.containerName ? `:${item.containerName}` : ''
                        }`}
                      />
                    </List.Item>
                  )}
                />
              ) : (
                <div>
                  <FormattedMessage id="noRecords" />
                </div>
              )}
            </div>
          )}
        </ProCard>
      </Modal>
    </>
  )
}

export default BatchUpgradeModal

function getAllPVCs(pvcs: PVCBasicInfo[]) {
  return pvcs.map((v) => ({
    key: v.uid,
    value: `${v.namespace}/${v.name}`,
  }))
}

const genNewJobName = () => {
  function generateRandomString(length: number): string {
    const characters = 'abcdefghijklmnopqrstuvwxyz'
    return Array.from({ length }, () =>
      characters.charAt(Math.floor(Math.random() * characters.length)),
    ).join('')
  }

  const randomString = generateRandomString(6)
  return 'jfs-upgrade-job-' + randomString
}
