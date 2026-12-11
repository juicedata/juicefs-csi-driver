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

import React, { useEffect, useMemo, useRef, useState } from 'react'
import { ProForm, ProFormList, ProFormText } from '@ant-design/pro-components'
import { Alert, AutoComplete, Col, Row, Segmented, Tag } from 'antd'
import { FormattedMessage, useIntl } from 'react-intl'

import { HiddenValue } from '@/components/config/global-settings.tsx'
import { usePVCsBasicInfo, useSCsBasic } from '@/hooks/pv-api.ts'
import { mountPodPatch, pvcSelector } from '@/types/config.ts'
import {
  formatMatchExpressions,
  getPVCSelectorMode,
  SelectorMode,
} from '@/utils/patch-analysis.ts'

const PVCSelectorForm: React.FC<{
  patch?: mountPodPatch
  onUpdateSelector?: (patch: Partial<pvcSelector>) => void
}> = ({ patch, onUpdateSelector }) => {
  const intl = useIntl()
  const derivedMode = getPVCSelectorMode(patch?.pvcSelector)
  const [mode, setMode] = useState<SelectorMode>(derivedMode)
  const prevDerivedModeRef = useRef<SelectorMode>(derivedMode)

  const showPVC = mode === 'pvc' || mode === 'combined'
  const showSC = mode === 'sc' || mode === 'combined'
  const showLabels = mode === 'labels' || mode === 'combined'

  const { data: pvcData } = usePVCsBasicInfo(showPVC)
  const { data: scNames } = useSCsBasic(showSC)

  useEffect(() => {
    if (prevDerivedModeRef.current !== derivedMode) {
      prevDerivedModeRef.current = derivedMode
      // Keep the user's selected editing mode when its input is temporarily cleared
      // (e.g. switching SC -> PVC clears SC before a PVC name is entered).
      if (derivedMode !== 'all') {
        setMode(derivedMode)
      }
    }
  }, [derivedMode])

  const pvcOptions = useMemo(() => {
    const byName = new Map<string, string[]>()
    for (const pvc of pvcData?.pvcs ?? []) {
      if (!pvc.name) continue
      const list = byName.get(pvc.name) ?? []
      if (pvc.namespace && !list.includes(pvc.namespace)) {
        list.push(pvc.namespace)
      }
      byName.set(pvc.name, list)
    }
    return [...byName.entries()]
      .sort(([a], [b]) => a.localeCompare(b))
      .map(([name, namespaces]) => ({
        value: name,
        searchText: `${name} ${namespaces.join(' ')}`.toLowerCase(),
        label: (
          <div className="config-autocomplete-option">
            <span className="config-autocomplete-main">{name}</span>
            {namespaces.length > 0 && (
              <span className="config-autocomplete-sub">
                {namespaces.join(', ')}
              </span>
            )}
          </div>
        ),
      }))
  }, [pvcData?.pvcs])

  const scOptions = useMemo(
    () =>
      (scNames ?? []).map((name) => ({
        value: name,
        label: <span className="config-autocomplete-main">{name}</span>,
      })),
    [scNames],
  )

  const handleModeChange = (next: SelectorMode) => {
    setMode(next)
    if (!onUpdateSelector) return
    switch (next) {
      case 'all':
        onUpdateSelector({
          matchName: undefined,
          matchStorageClassName: undefined,
          matchLabels: [],
          matchExpressions: undefined,
        })
        break
      case 'sc':
        onUpdateSelector({
          matchName: undefined,
          matchLabels: [],
          matchExpressions: undefined,
        })
        break
      case 'pvc':
        onUpdateSelector({
          matchStorageClassName: undefined,
          matchLabels: [],
          matchExpressions: undefined,
        })
        break
      case 'labels':
        onUpdateSelector({
          matchName: undefined,
          matchStorageClassName: undefined,
          matchExpressions: undefined,
        })
        break
      case 'combined':
        break
    }
  }

  const modeOptions = useMemo(() => {
    const base: Array<{ label: string; value: SelectorMode }> = [
      {
        label: intl.formatMessage({ id: 'selectorModeAll' }),
        value: 'all',
      },
      {
        label: intl.formatMessage({ id: 'selectorModeSC' }),
        value: 'sc',
      },
      {
        label: intl.formatMessage({ id: 'selectorModePVC' }),
        value: 'pvc',
      },
      {
        label: intl.formatMessage({ id: 'selectorModeLabels' }),
        value: 'labels',
      },
    ]
    if (mode === 'combined' || derivedMode === 'combined') {
      base.push({
        label: intl.formatMessage({ id: 'selectorModeCombined' }),
        value: 'combined',
      })
    }
    return base
  }, [intl, mode, derivedMode])

  return (
    <section className="config-subsection">
      <ProForm.Item
        name={['pvcSelector', 'matchExpressions']}
        hidden
        noStyle
      >
        <HiddenValue />
      </ProForm.Item>
      <div className="config-selector-header">
        <div className="config-subsection-title" style={{ marginBottom: 0 }}>
          <FormattedMessage id="selector" />
        </div>
        <Segmented<SelectorMode>
          size="small"
          value={mode}
          options={modeOptions}
          onChange={handleModeChange}
        />
      </div>

      {mode === 'all' && (
        <div className="config-selector-all-hint">
          <FormattedMessage id="selectorAllHint" />
        </div>
      )}

      {mode === 'combined' && (
        <Alert
          type="info"
          showIcon
          style={{ marginBottom: 12 }}
          message={<FormattedMessage id="selectorCombinedHint" />}
        />
      )}

      {(showPVC || showSC || showLabels) && (
        <Row gutter={[16, 4]}>
          {showPVC && (
            <Col xs={24} md={12}>
              <ProForm.Item
                name={['pvcSelector', 'matchName']}
                label={<FormattedMessage id="pvcName" />}
              >
                <AutoComplete
                  allowClear
                  options={pvcOptions}
                  placeholder="e.g. my-pvc"
                  filterOption={(inputValue, option) =>
                    (option?.searchText ?? '').includes(
                      inputValue.trim().toLowerCase(),
                    )
                  }
                />
              </ProForm.Item>
            </Col>
          )}
          {showSC && (
            <Col xs={24} md={12}>
              <ProForm.Item
                name={['pvcSelector', 'matchStorageClassName']}
                label={<FormattedMessage id="scName" />}
              >
                <AutoComplete
                  allowClear
                  options={scOptions}
                  placeholder="e.g. juicefs-sc"
                  filterOption={(inputValue, option) =>
                    String(option?.value ?? '')
                      .toLowerCase()
                      .includes(inputValue.trim().toLowerCase())
                  }
                />
              </ProForm.Item>
            </Col>
          )}
          {showLabels && (
            <Col xs={24} lg={12}>
              <div className="config-list-field">
                <ProFormList
                  name={['pvcSelector', 'matchLabels']}
                  label={<FormattedMessage id="pvcLabelMatch" />}
                  creatorButtonProps={{
                    position: 'bottom',
                    creatorButtonText: 'New',
                  }}
                >
                  <div className="config-kv-row">
                    <ProFormText name={['key']} placeholder="Key" />
                    <ProFormText name={['value']} placeholder="Value" />
                  </div>
                </ProFormList>
              </div>
            </Col>
          )}
          {mode === 'combined' &&
            Boolean(patch?.pvcSelector?.matchExpressions?.length) && (
              <Col span={24}>
                <div style={{ marginBottom: 12 }}>
                  <Tag style={{ marginInlineEnd: 0 }}>
                    matchExpressions:{' '}
                    {formatMatchExpressions(
                      patch?.pvcSelector?.matchExpressions,
                    )}
                  </Tag>
                </div>
              </Col>
            )}
        </Row>
      )}
    </section>
  )
}

export default PVCSelectorForm
