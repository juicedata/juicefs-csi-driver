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

import React, { useEffect, useMemo, useState } from 'react'
import {
  AutoComplete,
  Button,
  Checkbox,
  Input,
  InputNumber,
  List,
  message,
  Modal,
  Select,
  Space,
  Spin,
  Tooltip,
} from 'antd'
import { FormattedMessage } from 'react-intl'
import { useNavigate } from 'react-router-dom'
import { useDebounceValue } from 'usehooks-ts'

import PodToUpgradeTable from '@/components/pod-to-upgrade-table.tsx'
import {
  CreateUpgradeJobRequest,
  useCreateUpgradeJob,
  useSidecarUpgradeTargets,
} from '@/hooks/job-api.ts'
import { usePVCsBasicInfo, usePVCsWithUniqueId } from '@/hooks/pv-api.ts'
import { useNodes } from '@/hooks/use-api.ts'
import { PVCBasicInfo } from '@/types/k8s.ts'

const BatchUpgradeModalBody: React.FC<{
  onOk: () => void
  onCancel: () => void
}> = ({ onOk, onCancel }) => {
  const [selectedPVCName, setSelectedPVCName] = useState('')
  const [debouncedPVCName] = useDebounceValue(selectedPVCName, 400)
  const { data: selectedPVC } = usePVCsWithUniqueId(debouncedPVCName)
  const { data: pvcs, isValidating: pvcsLoading } = usePVCsBasicInfo()

  const [targetKind, setTargetKind] = useState<'mountPod' | 'sidecar'>(
    'mountPod',
  )
  const [sidecarNamespace, setSidecarNamespace] = useState('')
  const [debouncedSidecarNamespace] = useDebounceValue(sidecarNamespace, 300)
  const [selectedNode, setSelectedNode] = useState('')
  const [debouncedNode] = useDebounceValue(selectedNode, 300)
  const { data: nodes, isValidating: nodesLoading } = useNodes()
  const { data: sidecarTargets, isLoading: sidecarTargetsLoading } =
    useSidecarUpgradeTargets(
      targetKind === 'sidecar' ? debouncedSidecarNamespace : '',
    )

  const [worker, setWorker] = useState(1)
  const [ignoreError, setIgnoreError] = useState(false)
  const [force, setForce] = useState(false)
  const [newJobName, setNewJobName] = useState(() => genNewJobName())
  const [mountPodTargets, setMountPodTargets] = useState({
    hasTargets: false,
    loading: false,
  })
  const [sidecarPage, setSidecarPage] = useState({
    current: 1,
    pageSize: 10,
  })

  const [createState, actions] = useCreateUpgradeJob()
  const navigate = useNavigate()

  const nodeOptions = useMemo(
    () =>
      [
        'All Nodes',
        ...(nodes?.map((node) => node.metadata?.name || '').filter(Boolean) ||
          []),
      ].map((item) => ({ value: item })),
    [nodes],
  )

  const resolvedPVCName = selectedPVC?.PVC
    ? `${selectedPVC.PVC.metadata?.namespace}/${selectedPVC.PVC.metadata?.name}`
    : ''
  const uniqueId =
    selectedPVCName === debouncedPVCName && resolvedPVCName === selectedPVCName
      ? selectedPVC?.UniqueId || ''
      : ''
  const pvcNotFound =
    selectedPVCName !== '' &&
    selectedPVCName === debouncedPVCName &&
    selectedPVC === null

  const handleStartClick = () => {
    const request: CreateUpgradeJobRequest = {
      jobName: targetKind === 'sidecar' ? undefined : newJobName.trim(),
      targetKind,
      upgradeMethod: targetKind === 'sidecar' ? 'binary' : 'recreate',
      namespace:
        targetKind === 'sidecar' ? debouncedSidecarNamespace.trim() : undefined,
      nodeName: targetKind === 'sidecar' ? '' : debouncedNode,
      uniqueId: targetKind === 'sidecar' ? '' : uniqueId,
      worker,
      ignoreError,
    }
    actions
      .execute(request)
      .then((response) => {
        onOk()
        navigate(`/jobs/${response.jobName}`)
      })
      .catch((error: unknown) => {
        const errMsg =
          error instanceof Error ? error.message : String(error || 'Failed')
        void message.error(errMsg)
      })
  }

  useEffect(() => {
    if (targetKind === 'sidecar') {
      setSelectedPVCName('')
      setMountPodTargets({ hasTargets: false, loading: false })
      setSidecarPage((prev) => ({ ...prev, current: 1 }))
    }
  }, [targetKind])

  useEffect(() => {
    setSidecarPage((prev) => ({ ...prev, current: 1 }))
  }, [sidecarNamespace])

  const pvcResolved = selectedPVCName.trim() === '' || uniqueId !== ''
  const nodeSettled = selectedNode === debouncedNode
  const sidecarNsSettled = sidecarNamespace === debouncedSidecarNamespace
  const canStart =
    targetKind === 'sidecar'
      ? sidecarNsSettled &&
        debouncedSidecarNamespace.trim() !== '' &&
        ((sidecarTargets?.total || 0) > 0 || force)
      : pvcResolved &&
        nodeSettled &&
        ((!mountPodTargets.loading && mountPodTargets.hasTargets) || force)

  return (
    <Modal
      title={<FormattedMessage id="createUpgradeJob" />}
      onOk={handleStartClick}
      onCancel={onCancel}
      width="min(1040px, 92vw)"
      className="upgrade-job-modal"
      open={true}
      footer={() => (
        <Space>
          <Checkbox
            checked={force}
            onChange={(e) => setForce(e.target.checked)}
          >
            <Tooltip title={<FormattedMessage id="forceUpgradeHint" />}>
              <FormattedMessage id="forceUpgrade" />
            </Tooltip>
          </Checkbox>
          <Button
            disabled={!canStart}
            loading={createState.status === 'loading'}
            type="primary"
            key="start"
            onClick={handleStartClick}
          >
            <FormattedMessage id="start" />
          </Button>
        </Space>
      )}
    >
      <div className="upgrade-job-modal-controls">
        <Space size="middle" wrap style={{ width: '100%' }}>
          <Select
            value={targetKind}
            style={{ width: 140 }}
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
                allowClear
                onChange={(e) => setSidecarNamespace(e.target.value)}
                style={{ width: 260 }}
              />
              <InputNumber
                key="parallel num"
                style={{ width: 160 }}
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
                value={newJobName}
                style={{ width: 260 }}
                onChange={(e) => setNewJobName(e.target.value)}
              />
              <Tooltip
                title={
                  pvcNotFound ? <FormattedMessage id="pvcNotFound" /> : undefined
                }
              >
                <AutoComplete
                  key="select pvc"
                  allowClear
                  style={{ width: 210 }}
                  value={selectedPVCName}
                  status={pvcNotFound ? 'error' : undefined}
                  options={getAllPVCs(pvcs?.pvcs || [])}
                  filterOption={(inputValue, option) =>
                    option!.value
                      .toUpperCase()
                      .indexOf(inputValue.toUpperCase()) !== -1
                  }
                  suffixIcon={pvcsLoading ? <Spin size="small" /> : null}
                  placeholder={<FormattedMessage id="selectPVC" />}
                  onChange={(value) => setSelectedPVCName(value || '')}
                />
              </Tooltip>
              <AutoComplete
                key="select node"
                allowClear
                style={{ width: 190 }}
                value={selectedNode}
                options={nodeOptions}
                filterOption={(inputValue, option) =>
                  String(option?.value || '')
                    .toUpperCase()
                    .indexOf(inputValue.toUpperCase()) !== -1
                }
                suffixIcon={nodesLoading ? <Spin size="small" /> : null}
                placeholder="All Nodes"
                onChange={(value) => setSelectedNode(value || '')}
              />
              <InputNumber
                key="parallel num"
                style={{ width: 160 }}
                min={1}
                max={50}
                value={worker}
                addonBefore={<FormattedMessage id="parallelNum" />}
                onChange={(v) => {
                  setWorker(v || 1)
                }}
              />
              <Checkbox
                key="ignore error"
                checked={ignoreError}
                onChange={(e) => setIgnoreError(e.target.checked)}
              >
                <FormattedMessage id="ignoreError" />
              </Checkbox>
            </>
          )}
        </Space>
      </div>

      {targetKind === 'mountPod' ? (
        <PodToUpgradeTable
          nodeName={debouncedNode}
          uniqueId={uniqueId}
          onStatusChange={setMountPodTargets}
          enabled={pvcResolved}
        />
      ) : (
        <div style={{ marginTop: 16 }}>
          {sidecarNamespace.trim() === '' ? (
            <FormattedMessage id="sidecarUpgradeHint" />
          ) : !sidecarNsSettled || sidecarTargetsLoading ? (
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
    </Modal>
  )
}

const BatchUpgradeModal: React.FC<{
  modalOpen: boolean
  onOk: () => void
  onCancel: () => void
}> = ({ modalOpen, onOk, onCancel }) => {
  if (!modalOpen) {
    return null
  }
  return <BatchUpgradeModalBody onOk={onOk} onCancel={onCancel} />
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
