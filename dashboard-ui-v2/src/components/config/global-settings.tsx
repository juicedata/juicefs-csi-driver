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

import React from 'react'
import { ProForm } from '@ant-design/pro-components'
import { Collapse, Radio, Switch, Tag } from 'antd'
import { FormattedMessage } from 'react-intl'

import { Config, globalSwitches, GlobalSwitch } from '@/types/config.ts'

const SettingRow: React.FC<{
  item: GlobalSwitch
  control: React.ReactNode
  hint?: React.ReactNode
  editing?: boolean
}> = ({ item, control, hint, editing }) => (
  <div
    className={`global-setting-item${editing ? ' global-setting-item-edit' : ''}`}
  >
    <div className="global-setting-meta">
      <div className="global-setting-key">{item.key}</div>
      <div className="global-setting-desc">
        <FormattedMessage id={`${item.key}Desc`} />
      </div>
    </div>
    <div className="global-setting-control">
      {control}
      {hint && <div className="global-setting-hint">{hint}</div>}
    </div>
  </div>
)

const GlobalSettingsHeader: React.FC = () => (
  <span className="config-patch-title">
    <FormattedMessage id="globalSettings" />
  </span>
)

// GlobalSettingsForm edits the top-level switches of config.yaml. It must be
// rendered inside the ProForm that holds the Config value.
export const GlobalSettingsForm: React.FC = () => (
  <Collapse
    className="config-patch-collapse config-section-card"
    defaultActiveKey={[]}
    items={[
      {
        key: 'global',
        forceRender: true,
        label: <GlobalSettingsHeader />,
        children: (
          <div className="global-settings-grid">
            {globalSwitches.map((item) => (
              <SettingRow
                key={item.key}
                item={item}
                editing
                control={
                  item.optional ? (
                    <ProForm.Item name={item.key} noStyle>
                      <Radio.Group
                        aria-label={item.key}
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
                  ) : (
                    <ProForm.Item
                      name={item.key}
                      valuePropName="checked"
                      noStyle
                    >
                      <Switch size="small" aria-label={item.key} />
                    </ProForm.Item>
                  )
                }
                hint={
                  item.optional && item.defaultDesc ? (
                    <FormattedMessage id={item.defaultDesc} />
                  ) : undefined
                }
              />
            ))}
          </div>
        ),
      },
    ]}
  />
)

export const GlobalSettingsDetail: React.FC<{ config?: Config }> = ({
  config,
}) => {
  const renderStatus = (item: GlobalSwitch) => {
    const v = config?.[item.key]
    if (v === true || v === 'on') {
      return {
        tag: (
          <Tag color="success" style={{ marginInlineEnd: 0 }}>
            <FormattedMessage id="enabled" />
          </Tag>
        ),
      }
    }
    if (v === 'off' || (!item.optional && !v)) {
      return {
        tag: (
          <Tag style={{ marginInlineEnd: 0 }}>
            <FormattedMessage id="disabled" />
          </Tag>
        ),
      }
    }
    return {
      tag: (
        <Tag color="blue" style={{ marginInlineEnd: 0 }}>
          <FormattedMessage id="default" />
        </Tag>
      ),
      hint: item.defaultDesc ? (
        <FormattedMessage id={item.defaultDesc} />
      ) : undefined,
    }
  }

  return (
    <Collapse
      className="config-patch-collapse config-section-card"
      defaultActiveKey={[]}
      items={[
        {
          key: 'global',
          label: <GlobalSettingsHeader />,
          children: (
            <div className="global-settings-grid">
              {globalSwitches.map((item) => {
                const { tag, hint } = renderStatus(item)
                return (
                  <SettingRow
                    key={item.key}
                    item={item}
                    control={tag}
                    hint={hint}
                  />
                )
              })}
            </div>
          ),
        },
      ]}
    />
  )
}

// HiddenValue keeps a non-rendered value (e.g. the parsed origin config) in the
// form store so it is part of the values passed to onValuesChange.
export const HiddenValue: React.FC<{ value?: unknown }> = () => null
