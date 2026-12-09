import { useMemo, useRef, useState } from 'react';
import type { ChangeEvent } from 'react';
import { useTranslation } from 'react-i18next';
import {
  Alert,
  Button,
  Input,
  Modal,
  Radio,
  Segmented,
  Space,
  Table,
  Tag,
  Tooltip,
  Typography,
  message,
} from 'antd';
import type { ColumnsType } from 'antd/es/table';
import {
  CheckCircleOutlined,
  DeleteOutlined,
  EyeOutlined,
  SwapOutlined,
  UploadOutlined,
} from '@ant-design/icons';

import RemarkTemplateField from '@/components/form/RemarkTemplateField';
import type { Msg } from '@/utils';
import type {
  ClientMigrationApplyResponse,
  ClientMigrationPreviewItem,
  ClientMigrationPreviewResponse,
  ClientMigrationRequest,
  ClientRecord,
} from '@/schemas/client';

const MAX_IMPORT_FILE_BYTES = 4 * 1024 * 1024;

type MigrationMode = 'template' | 'mapping' | 'clear';
type MigrationScope = 'selected' | 'all';
type ImportFormat = 'auto' | 'csv' | 'json';

interface ClientMigrationModalProps {
  open: boolean;
  singleClient?: ClientRecord | null;
  selectedEmails: string[];
  totalClients: number;
  onOpenChange: (open: boolean) => void;
  onPreview: (req: ClientMigrationRequest) => Promise<Msg<ClientMigrationPreviewResponse>>;
  onApply: (req: ClientMigrationRequest) => Promise<Msg<ClientMigrationApplyResponse>>;
  onApplied?: (res: ClientMigrationApplyResponse) => void;
}

const WARNING_KEY_MAP: Record<string, { type: 'warning' | 'info'; key: string }> = {
  sub_disabled: { type: 'warning', key: 'pages.clients.migration.warnSubDisabled' },
  happ_autodetect_disabled: {
    type: 'warning',
    key: 'pages.clients.migration.warnHappAutoDetectDisabled',
  },
  overrides_global_migration: {
    type: 'info',
    key: 'pages.clients.migration.warnOverridesGlobal',
  },
  falls_back_to_global_migration: {
    type: 'info',
    key: 'pages.clients.migration.warnFallsBackGlobal',
  },
  clients_without_sub_id: {
    type: 'warning',
    key: 'pages.clients.migration.warnClientsWithoutSubId',
  },
};

export default function ClientMigrationModal({
  open,
  singleClient = null,
  selectedEmails,
  totalClients,
  onOpenChange,
  onPreview,
  onApply,
  onApplied,
}: ClientMigrationModalProps) {
  const { t } = useTranslation();
  const [messageApi, messageContextHolder] = message.useMessage();
  const fileInputRef = useRef<HTMLInputElement>(null);

  const isSingle = !!singleClient;
  const hasSelection = selectedEmails.length > 0;

  const [mode, setMode] = useState<MigrationMode>('template');
  const [scope, setScope] = useState<MigrationScope>(hasSelection ? 'selected' : 'all');
  const [urlValue, setUrlValue] = useState(singleClient?.subMigrationUrl || '');
  const [importFormat, setImportFormat] = useState<ImportFormat>('auto');
  const [importData, setImportData] = useState('');
  const [preview, setPreview] = useState<ClientMigrationPreviewResponse | null>(null);
  const [previewing, setPreviewing] = useState(false);
  const [applying, setApplying] = useState(false);

  // Reset form state during render whenever the modal opens for a new target.
  const openKey = open
    ? `${singleClient?.email ?? ''}|${singleClient?.subMigrationUrl ?? ''}|${selectedEmails.length}`
    : null;
  const [syncedOpenKey, setSyncedOpenKey] = useState(openKey);
  if (openKey !== syncedOpenKey) {
    setSyncedOpenKey(openKey);
    if (openKey !== null) {
      setPreview(null);
      setImportFormat('auto');
      setImportData('');
      setMode('template');
      setScope(singleClient || selectedEmails.length > 0 ? 'selected' : 'all');
      setUrlValue(singleClient?.subMigrationUrl || '');
    }
  }

  function clearPreview() {
    setPreview(null);
  }

  function buildRequest(): ClientMigrationRequest {
    if (isSingle && singleClient) {
      if (mode === 'clear') {
        return { mode: 'clear', scope: 'selected', emails: [singleClient.email] };
      }
      return {
        mode: 'template',
        scope: 'selected',
        emails: [singleClient.email],
        url: urlValue.trim(),
      };
    }
    if (mode === 'mapping') {
      return {
        mode: 'mapping',
        importFormat,
        importData,
      };
    }
    const targetScope: MigrationScope = scope === 'selected' && hasSelection ? 'selected' : 'all';
    if (mode === 'clear') {
      return {
        mode: 'clear',
        scope: targetScope,
        emails: targetScope === 'selected' ? selectedEmails : undefined,
      };
    }
    return {
      mode: 'template',
      scope: targetScope,
      emails: targetScope === 'selected' ? selectedEmails : undefined,
      url: urlValue.trim(),
    };
  }

  const canRunPreview = useMemo(() => {
    if (mode === 'template') return urlValue.trim().length > 0;
    if (mode === 'mapping') return importData.trim().length > 0;
    return true;
  }, [mode, urlValue, importData]);

  async function handlePreview() {
    setPreviewing(true);
    try {
      const msg = await onPreview(buildRequest());
      if (msg?.success && msg.obj) {
        setPreview(msg.obj);
      } else {
        setPreview(null);
      }
    } finally {
      setPreviewing(false);
    }
  }

  async function handleApply() {
    if (!preview?.canApply) return;
    setApplying(true);
    try {
      const msg = await onApply(buildRequest());
      if (msg?.success && msg.obj) {
        onApplied?.(msg.obj);
        onOpenChange(false);
      }
    } finally {
      setApplying(false);
    }
  }

  async function handleFileSelect(e: ChangeEvent<HTMLInputElement>) {
    const file = e.target.files?.[0];
    e.target.value = '';
    if (!file) return;
    if (file.size > MAX_IMPORT_FILE_BYTES) {
      messageApi.error(t('pages.clients.migration.fileTooLarge'));
      return;
    }
    const text = await file.text();
    const lower = file.name.toLowerCase();
    if (lower.endsWith('.json')) setImportFormat('json');
    else if (lower.endsWith('.csv')) setImportFormat('csv');
    else setImportFormat('auto');
    setImportData(text);
    clearPreview();
  }

  const previewColumns = useMemo<ColumnsType<ClientMigrationPreviewItem>>(
    () => [
      {
        title: t('pages.clients.client'),
        key: 'client',
        width: 170,
        render: (_v, item) => (
          <div>
            <div>{item.email || '—'}</div>
            {item.subId && (
              <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                {item.subId}
              </Typography.Text>
            )}
          </div>
        ),
      },
      {
        title: t('pages.clients.migration.statusColumn'),
        key: 'status',
        width: 110,
        render: (_v, item) => {
          const tagProps: Record<
            ClientMigrationPreviewItem['status'],
            { color: string; label: string }
          > = {
            ready: { color: 'green', label: t('pages.clients.migration.statusReady') },
            clear: { color: 'orange', label: t('pages.clients.migration.statusClear') },
            unchanged: { color: 'default', label: t('pages.clients.migration.statusUnchanged') },
            unmatched: { color: 'gold', label: t('pages.clients.migration.statusUnmatched') },
            invalid: { color: 'red', label: t('pages.clients.migration.statusInvalid') },
          };
          const cfg = tagProps[item.status];
          return <Tag color={cfg.color}>{cfg.label}</Tag>;
        },
      },
      {
        title: t('pages.clients.migration.resolvedUrlColumn'),
        key: 'resolved',
        render: (_v, item) => {
          if (item.status === 'invalid' || item.status === 'unmatched') {
            return <Typography.Text type="danger">{item.reason || item.targetUrl}</Typography.Text>;
          }
          if (item.status === 'clear') {
            return (
              <Typography.Text delete type="secondary">
                {item.currentUrl}
              </Typography.Text>
            );
          }
          const display = item.resolvedUrl || item.targetUrl || '—';
          return (
            <Tooltip title={display}>
              <Typography.Text code ellipsis style={{ maxWidth: 320, display: 'inline-block' }}>
                {display}
              </Typography.Text>
            </Tooltip>
          );
        },
      },
    ],
    [t],
  );

  const modeOptions = isSingle
    ? [
        { value: 'template', label: t('pages.clients.migration.modeSingleUrl') },
        { value: 'clear', label: t('pages.clients.migration.modeClear') },
      ]
    : [
        { value: 'template', label: t('pages.clients.migration.modeTemplate') },
        { value: 'mapping', label: t('pages.clients.migration.modeMapping') },
        { value: 'clear', label: t('pages.clients.migration.modeClear') },
      ];

  const modalTitle = isSingle
    ? t('pages.clients.migration.singleTitle', { email: singleClient.email })
    : t('pages.clients.migration.bulkTitle');

  return (
    <Modal
      open={open}
      title={
        <Space>
          <SwapOutlined aria-hidden />
          <span>{modalTitle}</span>
        </Space>
      }
      width={720}
      onCancel={() => onOpenChange(false)}
      destroyOnHidden
      footer={[
        <Button key="cancel" onClick={() => onOpenChange(false)}>
          {t('cancel')}
        </Button>,
        <Button
          key="preview"
          icon={<EyeOutlined aria-hidden />}
          loading={previewing}
          disabled={!canRunPreview || applying}
          onClick={handlePreview}
        >
          {t('pages.clients.migration.previewButton')}
        </Button>,
        <Button
          key="apply"
          type="primary"
          danger={mode === 'clear'}
          icon={
            mode === 'clear' ? <DeleteOutlined aria-hidden /> : <CheckCircleOutlined aria-hidden />
          }
          loading={applying}
          disabled={!preview?.canApply || previewing}
          onClick={handleApply}
        >
          {mode === 'clear'
            ? t('pages.clients.migration.confirmClearButton')
            : t('pages.clients.migration.confirmApplyButton')}
        </Button>,
      ]}
    >
      {messageContextHolder}
      <Space orientation="vertical" size="middle" style={{ width: '100%' }}>
        <Alert type="info" showIcon title={t('pages.clients.migration.nonDestructiveHint')} />

        {isSingle && singleClient && (
          <Space wrap size="small">
            <Tag color="blue">{singleClient.email}</Tag>
            {singleClient.subId ? (
              <Tag>{`Sub ID: ${singleClient.subId}`}</Tag>
            ) : (
              <Tag color="warning">{t('pages.clients.migration.noSubIdTag')}</Tag>
            )}
            {singleClient.subMigrationUrl && (
              <Tag color="purple">{t('pages.clients.migration.activeTag')}</Tag>
            )}
          </Space>
        )}

        <Segmented
          block
          value={mode}
          options={modeOptions}
          onChange={(v) => {
            setMode(v as MigrationMode);
            clearPreview();
          }}
        />

        {!isSingle && mode !== 'mapping' && (
          <div>
            <Typography.Text strong style={{ display: 'block', marginBottom: 6 }}>
              {t('pages.clients.migration.targetScopeLabel')}
            </Typography.Text>
            <Radio.Group
              value={scope}
              onChange={(e) => {
                setScope(e.target.value as MigrationScope);
                clearPreview();
              }}
            >
              {hasSelection && (
                <Radio value="selected">
                  {t('pages.clients.migration.scopeSelected', { count: selectedEmails.length })}
                </Radio>
              )}
              <Radio value="all">
                {t('pages.clients.migration.scopeAll', { count: totalClients })}
              </Radio>
            </Radio.Group>
          </div>
        )}

        {mode === 'template' && (
          <div>
            <Typography.Text strong style={{ display: 'block', marginBottom: 6 }}>
              {t('pages.clients.migration.urlFieldLabel')}
            </Typography.Text>
            <RemarkTemplateField
              metadataOnly
              value={urlValue}
              placeholder="https://new.example.com/sub/{{SUB_ID}}"
              aria-label={t('pages.clients.migration.urlFieldLabel')}
              onChange={(v) => {
                setUrlValue(v);
                clearPreview();
              }}
            />
            <Typography.Text
              type="secondary"
              style={{ display: 'block', marginTop: 6, fontSize: 12 }}
            >
              {t('pages.clients.migration.urlFieldHelp')}
            </Typography.Text>
          </div>
        )}

        {mode === 'mapping' && (
          <div>
            <div
              style={{
                display: 'flex',
                justifyContent: 'space-between',
                alignItems: 'center',
                flexWrap: 'wrap',
                gap: 8,
                marginBottom: 8,
              }}
            >
              <Radio.Group
                size="small"
                optionType="button"
                value={importFormat}
                onChange={(e) => {
                  setImportFormat(e.target.value as ImportFormat);
                  clearPreview();
                }}
                options={[
                  { value: 'auto', label: t('pages.clients.migration.formatAuto') },
                  { value: 'csv', label: 'CSV' },
                  { value: 'json', label: 'JSON' },
                ]}
              />
              <div>
                <input
                  ref={fileInputRef}
                  type="file"
                  accept=".csv,.json,.txt"
                  style={{ display: 'none' }}
                  onChange={handleFileSelect}
                />
                <Button
                  size="small"
                  icon={<UploadOutlined aria-hidden />}
                  onClick={() => fileInputRef.current?.click()}
                >
                  {t('pages.clients.migration.uploadFile')}
                </Button>
              </div>
            </div>
            <Input.TextArea
              rows={6}
              value={importData}
              onChange={(e) => {
                setImportData(e.target.value);
                clearPreview();
              }}
              placeholder={
                'subId,url\nabcd1234,https://remnawave.example.com/api/sub/new-token\n\n// or JSON:\n{"abcd1234": "https://remnawave.example.com/api/sub/new-token"}'
              }
              style={{ fontFamily: 'monospace' }}
              aria-label={t('pages.clients.migration.mappingInputLabel')}
            />
            <Typography.Text
              type="secondary"
              style={{ display: 'block', marginTop: 6, fontSize: 12 }}
            >
              {t('pages.clients.migration.mappingHelp')}
            </Typography.Text>
          </div>
        )}

        {mode === 'clear' && (
          <Alert type="warning" showIcon title={t('pages.clients.migration.clearDescription')} />
        )}

        {preview && (
          <Space orientation="vertical" size="small" style={{ width: '100%' }}>
            <Space wrap size="small">
              <Tag color="blue">
                {t('pages.clients.migration.summaryTargeted', { count: preview.totalTargeted })}
              </Tag>
              {preview.readyCount > 0 && (
                <Tag color="green">
                  {t('pages.clients.migration.summaryReady', { count: preview.readyCount })}
                </Tag>
              )}
              {preview.clearCount > 0 && (
                <Tag color="orange">
                  {t('pages.clients.migration.summaryClear', { count: preview.clearCount })}
                </Tag>
              )}
              {preview.unchangedCount > 0 && (
                <Tag>
                  {t('pages.clients.migration.summaryUnchanged', { count: preview.unchangedCount })}
                </Tag>
              )}
              {preview.unmatchedCount > 0 && (
                <Tag color="gold">
                  {t('pages.clients.migration.summaryUnmatched', { count: preview.unmatchedCount })}
                </Tag>
              )}
              {preview.invalidCount > 0 && (
                <Tag color="red">
                  {t('pages.clients.migration.summaryInvalid', { count: preview.invalidCount })}
                </Tag>
              )}
            </Space>

            {preview.warnings.map((code) => {
              const cfg = WARNING_KEY_MAP[code];
              if (!cfg) return null;
              return <Alert key={code} type={cfg.type} showIcon title={t(cfg.key)} />;
            })}

            {preview.invalidCount > 0 && (
              <Alert
                type="error"
                showIcon
                title={t('pages.clients.migration.invalidBlockingNotice', {
                  count: preview.invalidCount,
                })}
              />
            )}

            {preview.truncated && (
              <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                {t('pages.clients.migration.previewTruncated', {
                  shown: preview.items.length,
                  total: preview.totalItems,
                })}
              </Typography.Text>
            )}

            <Table<ClientMigrationPreviewItem>
              size="small"
              rowKey={(item) => `${item.email}|${item.subId}|${item.status}|${item.targetUrl}`}
              columns={previewColumns}
              dataSource={preview.items}
              pagination={false}
              scroll={{ y: 240 }}
            />
          </Space>
        )}
      </Space>
    </Modal>
  );
}
