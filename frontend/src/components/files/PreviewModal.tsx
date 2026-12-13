'use client';

import { Icon } from '@/components/Icon';
import { api, downloadUrl, inlineUrl, type FileItem } from '@/lib/api';
import { formatBytes, formatModified } from '@/lib/format';
import { Modal } from './Dialogs';
import { PreviewBody } from './PreviewBody';

export function PreviewModal({
  file,
  onClose,
  onShare,
  onVersions,
}: {
  file: FileItem;
  onClose: () => void;
  onShare?: (f: FileItem) => void;
  onVersions?: (f: FileItem) => void;
}) {
  return (
    <Modal title={file.name} onClose={onClose} wide>
      <div className="modal-body preview-modal">
        <div className="preview-bar">
          <span className="muted">
            {formatBytes(file.size_bytes)} · modified {formatModified(file.updated_at)}
          </span>
          <span className="preview-actions">
            {onVersions && (
              <button type="button" className="btn btn-quiet btn-with-icon" onClick={() => onVersions(file)}>
                <Icon name="history" size={16} />
                <span>Versions</span>
              </button>
            )}
            {onShare && (
              <button type="button" className="btn btn-quiet btn-with-icon" onClick={() => onShare(file)}>
                <Icon name="link" size={16} />
                <span>Share</span>
              </button>
            )}
            <a className="btn btn-primary btn-with-icon" href={downloadUrl(file.id)} download={file.name}>
              <Icon name="download" size={16} />
              <span>Download</span>
            </a>
          </span>
        </div>
        <div className="preview-stage">
          <PreviewBody name={file.name} inlineSrc={inlineUrl(file.id)} load={() => api.preview(file.id).then((r) => r.preview)} />
        </div>
      </div>
    </Modal>
  );
}
