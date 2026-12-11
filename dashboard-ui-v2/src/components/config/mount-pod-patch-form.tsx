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

import React from 'react'
import {
  ProForm,
  ProFormDependency,
  ProFormList,
  ProFormSelect,
  ProFormText,
} from '@ant-design/pro-components'
import {
  AutoComplete,
  Checkbox,
  Col,
  Divider,
  InputNumber,
  Radio,
  Row,
  Select,
  Tag,
  Tooltip,
} from 'antd'
import { QuestionCircleOutlined } from '@ant-design/icons'
import { FormattedMessage, useIntl } from 'react-intl'

import { HiddenValue } from '@/components/config/global-settings.tsx'
import MountImageInput from '@/components/config/mount-image-input.tsx'
import PVCSelectorForm from '@/components/config/pvc-selector-form.tsx'
import {
  isManagedAnnotationKey,
  mountPodPatch,
  pvcSelector,
} from '@/types/config.ts'
import {
  validateCPUQuantity,
  validateEnvVarName,
  validateGoDuration,
  validateK8sKey,
  validateLabelValue,
  validateMemoryQuantity,
  validDnsPolicies,
} from '@/utils/k8s-validation.ts'

const MountPodPatchForm: React.FC<{
  patch?: mountPodPatch
  onUpdateSelector?: (patch: Partial<pvcSelector>) => void
}> = (props) => {
  const { patch, onUpdateSelector } = props
  const intl = useIntl()

  return (
    <div className="config-patch-form">
      <ProForm.Item name="_origin" hidden noStyle>
        <HiddenValue />
      </ProForm.Item>

      <PVCSelectorForm patch={patch} onUpdateSelector={onUpdateSelector} />

      <Divider className="config-subsection-divider" />

      <section className="config-subsection">
        <div className="config-subsection-title">
          <FormattedMessage id="basicPatch" />
        </div>

        <Row gutter={[16, 4]}>
          <Col xs={24} md={12}>
            <ProForm.Item
              name={'ceMountImage'}
              label={<FormattedMessage id="ceImage" />}
            >
              <MountImageInput
                edition="ce"
                placeholder="juicedata/mount:ce-..."
              />
            </ProForm.Item>
          </Col>
          <Col xs={24} md={12}>
            <ProForm.Item
              name={'eeMountImage'}
              label={<FormattedMessage id="eeImage" />}
            >
              <MountImageInput
                edition="ee"
                placeholder="juicedata/mount:ee-..."
              />
            </ProForm.Item>
          </Col>

          <Col xs={24} md={6}>
            <ProForm.Item name={'imagePullPolicy'} label="imagePullPolicy">
              <Select
                allowClear
                placeholder="Default"
                options={['Always', 'IfNotPresent', 'Never'].map((v) => ({
                  label: v,
                  value: v,
                }))}
              />
            </ProForm.Item>
          </Col>
          <Col xs={24} md={6}>
            <ProForm.Item name={'dnsPolicy'} label="dnsPolicy">
              <Select
                allowClear
                placeholder="Default"
                options={[...validDnsPolicies].map((v) => ({
                  label: v,
                  value: v,
                }))}
              />
            </ProForm.Item>
          </Col>
          <Col xs={24} md={6}>
            <ProForm.Item
              name={'terminationGracePeriodSeconds'}
              label="terminationGracePeriodSeconds"
            >
              <InputNumber
                min={0}
                style={{ width: '100%' }}
                placeholder="Default"
              />
            </ProForm.Item>
          </Col>
          <Col xs={24} md={6}>
            <ProFormText
              name="deleteDelay"
              label={
                <span>
                  <FormattedMessage id="deleteDelay" />{' '}
                  <Tooltip title={<FormattedMessage id="deleteDelayTooltip" />}>
                    <QuestionCircleOutlined style={{ color: '#8c8c8c' }} />
                  </Tooltip>
                </span>
              }
              placeholder="e.g. 5m, 1h, 0s"
              fieldProps={{ allowClear: true }}
              rules={[{ validator: validateGoDuration }]}
            />
          </Col>

          <Col xs={24}>
            <div className="config-inline-switches">
              <div className="config-inline-switch-item">
                <span className="config-inline-switch-label">hostNetwork</span>
                <ProForm.Item
                  name={'hostNetwork'}
                  initialValue="default"
                  noStyle
                >
                  <Radio.Group
                    aria-label="hostNetwork"
                    optionType="button"
                    buttonStyle="solid"
                    size="small"
                  >
                    <Radio.Button value="default">
                      <FormattedMessage id="default" />
                    </Radio.Button>
                    <Radio.Button value="on">
                      <FormattedMessage id="enabled" />
                    </Radio.Button>
                    <Radio.Button value="off">
                      <FormattedMessage id="disabled" />
                    </Radio.Button>
                  </Radio.Group>
                </ProForm.Item>
              </div>
              <div className="config-inline-switch-item">
                <span className="config-inline-switch-label">hostPID</span>
                <ProForm.Item name={'hostPID'} initialValue="default" noStyle>
                  <Radio.Group
                    aria-label="hostPID"
                    optionType="button"
                    buttonStyle="solid"
                    size="small"
                  >
                    <Radio.Button value="default">
                      <FormattedMessage id="default" />
                    </Radio.Button>
                    <Radio.Button value="on">
                      <FormattedMessage id="enabled" />
                    </Radio.Button>
                    <Radio.Button value="off">
                      <FormattedMessage id="disabled" />
                    </Radio.Button>
                  </Radio.Group>
                </ProForm.Item>
              </div>
              <div className="config-inline-switch-item">
                <span className="config-inline-switch-label">
                  <FormattedMessage id="cleanCache" />{' '}
                  <Tooltip title={<FormattedMessage id="cleanCacheTooltip" />}>
                    <QuestionCircleOutlined style={{ color: '#8c8c8c' }} />
                  </Tooltip>
                </span>
                <ProForm.Item
                  name={'cleanCache'}
                  initialValue="default"
                  noStyle
                >
                  <Radio.Group
                    aria-label="juicefs-clean-cache"
                    optionType="button"
                    buttonStyle="solid"
                    size="small"
                  >
                    <Radio.Button value="default">
                      <FormattedMessage id="default" />
                    </Radio.Button>
                    <Radio.Button value="on">
                      <FormattedMessage id="enabled" />
                    </Radio.Button>
                    <Radio.Button value="off">
                      <FormattedMessage id="disabled" />
                    </Radio.Button>
                  </Radio.Group>
                </ProForm.Item>
              </div>
            </div>
          </Col>
        </Row>

        <div className="config-resource-header">
          <span className="config-resource-hint">
            <FormattedMessage id="resourcesSectionHint" />
          </span>
          <span className="config-resource-clear-toggle">
            <ProForm.Item name="clearResources" valuePropName="checked" noStyle>
              <Checkbox>
                <FormattedMessage id="clearResources" />
              </Checkbox>
            </ProForm.Item>
            <Tooltip title={<FormattedMessage id="clearResourcesTooltip" />}>
              <QuestionCircleOutlined style={{ color: '#8c8c8c' }} />
            </Tooltip>
          </span>
        </div>

        <ProFormDependency name={['clearResources']}>
          {({ clearResources }) => (
            <Row gutter={[16, 12]} style={{ marginBottom: 16 }}>
              <Col xs={24} md={12}>
                <div
                  className={`config-resource-box${clearResources ? ' config-resource-box-disabled' : ''}`}
                >
                  <div className="config-resource-box-title">
                    <FormattedMessage id="resourceRequests" />
                  </div>
                  <Row gutter={12}>
                    <Col span={12}>
                      <ProFormText
                        name={['resources', 'requests', 'cpu']}
                        label={<FormattedMessage id="cpu" />}
                        placeholder="e.g. 100m"
                        disabled={Boolean(clearResources)}
                        rules={
                          clearResources
                            ? []
                            : [{ validator: validateCPUQuantity }]
                        }
                      />
                    </Col>
                    <Col span={12}>
                      <ProFormText
                        name={['resources', 'requests', 'memory']}
                        label={<FormattedMessage id="memory" />}
                        placeholder="e.g. 256Mi"
                        disabled={Boolean(clearResources)}
                        rules={
                          clearResources
                            ? []
                            : [{ validator: validateMemoryQuantity }]
                        }
                      />
                    </Col>
                  </Row>
                </div>
              </Col>
              <Col xs={24} md={12}>
                <div
                  className={`config-resource-box${clearResources ? ' config-resource-box-disabled' : ''}`}
                >
                  <div className="config-resource-box-title">
                    <FormattedMessage id="resourceLimits" />
                  </div>
                  <Row gutter={12}>
                    <Col span={12}>
                      <ProFormText
                        name={['resources', 'limits', 'cpu']}
                        label={<FormattedMessage id="cpu" />}
                        placeholder="e.g. 2"
                        disabled={Boolean(clearResources)}
                        rules={
                          clearResources
                            ? []
                            : [{ validator: validateCPUQuantity }]
                        }
                      />
                    </Col>
                    <Col span={12}>
                      <ProFormText
                        name={['resources', 'limits', 'memory']}
                        label={<FormattedMessage id="memory" />}
                        placeholder="e.g. 2Gi"
                        disabled={Boolean(clearResources)}
                        rules={
                          clearResources
                            ? []
                            : [{ validator: validateMemoryQuantity }]
                        }
                      />
                    </Col>
                  </Row>
                </div>
              </Col>
            </Row>
          )}
        </ProFormDependency>

        <Row gutter={[16, 12]}>
          <Col xs={24} lg={12}>
            <div className="config-list-field">
              <ProFormList
                name={'labels'}
                label={<FormattedMessage id="labels" />}
                creatorButtonProps={{
                  position: 'bottom',
                  creatorButtonText: 'New',
                }}
              >
                <div className="config-kv-row">
                  <ProFormText
                    name={['key']}
                    placeholder="Key"
                    rules={[{ validator: validateK8sKey }]}
                  />
                  <ProFormText
                    name={['value']}
                    placeholder="Value"
                    rules={[{ validator: validateLabelValue }]}
                  />
                </div>
              </ProFormList>
            </div>
          </Col>

          <Col xs={24} lg={12}>
            <div className="config-list-field">
              <ProFormList
                name={'annotations'}
                label={<FormattedMessage id="annotations" />}
                creatorButtonProps={{
                  position: 'bottom',
                  creatorButtonText: 'New',
                }}
              >
                <div className="config-kv-row">
                  <ProFormText
                    name={['key']}
                    placeholder="Key"
                    rules={[
                      { validator: validateK8sKey },
                      {
                        validator: (_, value: string) => {
                          if (isManagedAnnotationKey(value?.trim())) {
                            return Promise.reject(
                              new Error(
                                intl.formatMessage(
                                  { id: 'annotationManagedHint' },
                                  { key: value.trim() },
                                ),
                              ),
                            )
                          }
                          return Promise.resolve()
                        },
                      },
                    ]}
                  />
                  <ProFormText name={['value']} placeholder="Value" />
                </div>
              </ProFormList>
            </div>
          </Col>

          <Col xs={24} lg={12}>
            <div className="config-list-field">
              <ProFormList
                name={'mountOptions'}
                label={<FormattedMessage id="mountOptions" />}
                creatorButtonProps={{
                  position: 'bottom',
                  creatorButtonText: 'New',
                }}
              >
                <div className="config-single-row">
                  <ProFormText
                    name={['value']}
                    placeholder="e.g. buffer-size=4G"
                  />
                </div>
              </ProFormList>
            </div>
          </Col>

          <Col xs={24} lg={12}>
            <div className="config-list-field">
              <ProFormList
                name={'cacheDirs'}
                label={<FormattedMessage id="cacheDir" />}
                creatorButtonProps={{
                  position: 'bottom',
                  creatorButtonText: 'New',
                }}
                creatorRecord={{
                  type: 'HostPath',
                  path: '',
                }}
              >
                <div className="config-dynamic-row">
                  <ProFormSelect
                    name="type"
                    valueEnum={{
                      HostPath: 'HostPath',
                      PVC: 'PVC',
                      EmptyDir: 'EmptyDir',
                    }}
                    required={true}
                    placeholder="Type"
                    fieldProps={{ style: { width: 120 } }}
                    rules={[
                      {
                        required: true,
                        message: 'Please select cache type!',
                      },
                    ]}
                  />

                  <ProFormDependency name={['type']}>
                    {({ type }) => {
                      switch (type) {
                        case 'HostPath':
                          return (
                            <ProFormText
                              name="path"
                              placeholder="Host path"
                              required
                              rules={[
                                {
                                  required: true,
                                  message:
                                    'Path is required when type is HostPath!',
                                },
                              ]}
                            />
                          )
                        case 'PVC':
                          return (
                            <ProFormText
                              name="name"
                              placeholder="PVC name"
                              required
                              rules={[
                                {
                                  required: true,
                                  message:
                                    'Name is required when type is PVC!',
                                },
                              ]}
                            />
                          )
                        case 'EmptyDir':
                          return (
                            <>
                              <ProForm.Item name="medium">
                                <AutoComplete
                                  allowClear
                                  placeholder="Medium"
                                  style={{ width: 150 }}
                                  options={[
                                    { label: 'Memory', value: 'Memory' },
                                    { label: 'HugePages', value: 'HugePages' },
                                    {
                                      label: 'HugePages-2Mi',
                                      value: 'HugePages-2Mi',
                                    },
                                    {
                                      label: 'HugePages-1Gi',
                                      value: 'HugePages-1Gi',
                                    },
                                  ]}
                                />
                              </ProForm.Item>
                              <ProFormText
                                name="sizeLimit"
                                placeholder="Size Limit (e.g. 1Gi)"
                                rules={[{ validator: validateMemoryQuantity }]}
                              />
                            </>
                          )
                        case 'Ephemeral':
                          return (
                            <>
                              <ProForm.Item
                                name="storageClassName"
                                hidden
                                noStyle
                              >
                                <HiddenValue />
                              </ProForm.Item>
                              <ProForm.Item name="storage" hidden noStyle>
                                <HiddenValue />
                              </ProForm.Item>
                              <ProForm.Item name="accessModes" hidden noStyle>
                                <HiddenValue />
                              </ProForm.Item>
                              <Tag style={{ marginInlineEnd: 0 }}>
                                Ephemeral (YAML)
                              </Tag>
                            </>
                          )
                      }
                      return null
                    }}
                  </ProFormDependency>
                </div>
              </ProFormList>
            </div>
          </Col>

          <Col span={24}>
            <div className="config-list-field">
              <ProFormList
                name={'env'}
                label={<FormattedMessage id="envs" />}
                creatorButtonProps={{
                  position: 'bottom',
                  creatorButtonText: 'New',
                }}
                creatorRecord={{
                  name: '',
                  valueType: 'value',
                }}
              >
                <div className="config-dynamic-row">
                  <ProFormText
                    name={'name'}
                    placeholder="Name"
                    required
                    rules={[
                      {
                        required: true,
                        message: 'Name is required!',
                      },
                      { validator: validateEnvVarName },
                    ]}
                  />

                  <ProFormSelect
                    name="valueType"
                    valueEnum={{
                      value: 'Value',
                      configMapKeyRef: 'ConfigMap',
                      secretKeyRef: 'Secret',
                      fieldRef: 'FieldRef',
                    }}
                    placeholder="Type"
                    initialValue="value"
                    fieldProps={{ style: { width: 130 } }}
                  />

                  <ProFormDependency name={['valueType']}>
                    {({ valueType }) => {
                      switch (valueType) {
                        case 'value':
                          return (
                            <ProFormText name="value" placeholder="Value" />
                          )
                        case 'configMapKeyRef':
                          return (
                            <>
                              <ProFormText
                                name={[
                                  'valueFrom',
                                  'configMapKeyRef',
                                  'name',
                                ]}
                                placeholder="ConfigMap Name"
                                required
                                rules={[
                                  {
                                    required: true,
                                    message: 'ConfigMap name is required!',
                                  },
                                ]}
                              />
                              <ProFormText
                                name={['valueFrom', 'configMapKeyRef', 'key']}
                                placeholder="Key"
                                required
                                rules={[
                                  {
                                    required: true,
                                    message: 'Key is required!',
                                  },
                                ]}
                              />
                              <ProForm.Item
                                name={[
                                  'valueFrom',
                                  'configMapKeyRef',
                                  'optional',
                                ]}
                                hidden
                                noStyle
                              >
                                <HiddenValue />
                              </ProForm.Item>
                            </>
                          )
                        case 'secretKeyRef':
                          return (
                            <>
                              <ProFormText
                                name={['valueFrom', 'secretKeyRef', 'name']}
                                placeholder="Secret Name"
                                required
                                rules={[
                                  {
                                    required: true,
                                    message: 'Secret name is required!',
                                  },
                                ]}
                              />
                              <ProFormText
                                name={['valueFrom', 'secretKeyRef', 'key']}
                                placeholder="Key"
                                required
                                rules={[
                                  {
                                    required: true,
                                    message: 'Key is required!',
                                  },
                                ]}
                              />
                              <ProForm.Item
                                name={['valueFrom', 'secretKeyRef', 'optional']}
                                hidden
                                noStyle
                              >
                                <HiddenValue />
                              </ProForm.Item>
                            </>
                          )
                        case 'fieldRef':
                          return (
                            <>
                              <ProFormText
                                name={['valueFrom', 'fieldRef', 'fieldPath']}
                                placeholder="Field Path (e.g., metadata.name)"
                                required
                                rules={[
                                  {
                                    required: true,
                                    message: 'Field path is required!',
                                  },
                                ]}
                              />
                              <ProForm.Item
                                name={['valueFrom', 'fieldRef', 'apiVersion']}
                                hidden
                                noStyle
                              >
                                <HiddenValue />
                              </ProForm.Item>
                            </>
                          )
                        case 'unsupported':
                          return (
                            <>
                              <ProForm.Item name="valueFrom" hidden noStyle>
                                <HiddenValue />
                              </ProForm.Item>
                              <Tag style={{ marginInlineEnd: 0 }}>
                                valueFrom (YAML)
                              </Tag>
                            </>
                          )
                        default:
                          return (
                            <ProFormText name="value" placeholder="Value" />
                          )
                      }
                    }}
                  </ProFormDependency>
                </div>
              </ProFormList>
            </div>
          </Col>
        </Row>
      </section>
    </div>
  )
}

export default MountPodPatchForm
