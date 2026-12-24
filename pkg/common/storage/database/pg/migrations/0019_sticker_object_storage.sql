-- Sticker artwork moved out of the server binary into RustFS.
--
-- Backward compatible by construction:
--   * every new column is additive with a default, so old code keeps working;
--   * file_path / thumbnail_path stay populated (they still identify the embedded asset and are
--     used as the fallback download path while objects are being migrated);
--   * url on im_sticker_custom_asset stays as the legacy value; object_key is the new source of
--     truth and is only filled after the object is proven to exist.
--
-- Object layout (bucket = aim, nginx entry = https://file.aim.alsoapp.com/aim/...):
--   sticker/official/<pack_id>/<asset_id>.<ext>
--   sticker/official/<pack_id>/<asset_id>.thumb.png
--   sticker/custom/<user_id>/<asset_id>.<ext>

alter table im_sticker_sticker
  add column if not exists object_key           varchar(512) not null default '',
  add column if not exists thumbnail_object_key varchar(512) not null default '',
  add column if not exists object_verified_at   timestamptz,
  add column if not exists object_error         text not null default '';

create index if not exists idx_im_sticker_sticker_object_key on im_sticker_sticker(object_key);

alter table im_sticker_custom_asset
  add column if not exists object_key varchar(512) not null default '',
  add column if not exists mime_type  varchar(64)  not null default '',
  add column if not exists status     varchar(32)  not null default 'active',
  add column if not exists deleted_at timestamptz;

create index if not exists idx_im_sticker_custom_object_key on im_sticker_custom_asset(object_key);
create index if not exists idx_im_sticker_custom_owner_status on im_sticker_custom_asset(owner_user_id, status);

-- Migration ledger: one row per object key, so a re-run resumes instead of re-uploading, and
-- failures stay visible for the ops tool instead of silently leaving DB and storage out of sync.
create table if not exists im_sticker_object_migration (
  object_key  varchar(512) primary key,
  asset_id    varchar(160) not null default '',
  pack_id     varchar(128) not null default '',
  kind        varchar(32)  not null default 'official',
  source_path varchar(512) not null default '',
  sha256      varchar(64)  not null default '',
  size_bytes  bigint       not null default 0,
  status      varchar(32)  not null default 'pending',
  attempts    integer      not null default 0,
  last_error  text         not null default '',
  created_at  timestamptz  not null default now(),
  updated_at  timestamptz  not null default now()
);

create index if not exists idx_im_sticker_migration_status on im_sticker_object_migration(status, kind);

comment on column im_sticker_sticker.object_key is 'RustFS 对象键（sticker/official/<pack>/<asset>.<ext>）；空表示尚未迁移，仍走内嵌资源';
comment on column im_sticker_custom_asset.object_key is 'RustFS 对象键（sticker/custom/<user>/<asset>.<ext> 或聊天图片对象键）';
comment on column im_sticker_custom_asset.status is 'active | deleted（软删除）；物理删除前必须经过引用检查';