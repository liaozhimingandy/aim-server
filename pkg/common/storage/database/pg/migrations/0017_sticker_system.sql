-- Sticker system: official catalog mirror, per-user installed packs, favorites and recent usage.
-- Official catalog data is synced from the server-embedded manifest on startup.
-- User data is isolated by AIM user_id and never mutates the official catalog.

create table if not exists im_sticker_pack (
  pack_id                 varchar(128) primary key,
  name                    varchar(128) not null,
  description             text not null default '',
  category                varchar(64) not null default '',
  cover                   varchar(512) not null default '',
  version                 integer not null default 1,
  author                  varchar(256) not null default '',
  source_url              varchar(1024) not null default '',
  license                 varchar(128) not null default '',
  attribution             text not null default '',
  license_notes           text not null default '',
  commercial_use          boolean not null default false,
  modification_allowed    boolean not null default false,
  redistribution_allowed  boolean not null default false,
  status                  varchar(32) not null default 'published',
  download_size           bigint not null default 0,
  sticker_count           integer not null default 0,
  created_at              timestamptz not null default now(),
  updated_at              timestamptz not null default now()
);

create table if not exists im_sticker_sticker (
  asset_id                  varchar(160) primary key,
  pack_id                   varchar(128) not null references im_sticker_pack(pack_id) on delete cascade,
  sticker_id                varchar(160) not null,
  alt_text                  varchar(256) not null default '',
  format                    varchar(32) not null default 'png',
  file_path                 varchar(512) not null,
  thumbnail_path            varchar(512) not null,
  sha256                    varchar(64) not null,
  size_bytes                bigint not null default 0,
  width                     integer not null default 0,
  height                    integer not null default 0,
  frame_count               integer not null default 1,
  duration_ms               bigint not null default 0,
  sort_order                integer not null default 0,
  created_at                timestamptz not null default now(),
  unique (pack_id, sticker_id)
);
create index if not exists idx_im_sticker_sticker_pack on im_sticker_sticker(pack_id, sort_order);

create table if not exists im_sticker_user_pack (
  user_id     varchar(160) not null,
  pack_id     varchar(128) not null references im_sticker_pack(pack_id) on delete cascade,
  sort_order  integer not null default 0,
  created_at  timestamptz not null default now(),
  updated_at  timestamptz not null default now(),
  primary key (user_id, pack_id)
);
create index if not exists idx_im_sticker_user_pack_user on im_sticker_user_pack(user_id, sort_order);

-- A favorite references either an official catalog asset or a user-owned custom asset.
create table if not exists im_sticker_favorite (
  user_id     varchar(160) not null,
  asset_id    varchar(160) not null,
  pack_id     varchar(128) not null default '',
  sticker_id  varchar(160) not null default '',
  created_at  timestamptz not null default now(),
  primary key (user_id, asset_id)
);
create index if not exists idx_im_sticker_favorite_user on im_sticker_favorite(user_id, created_at desc);

create table if not exists im_sticker_recent (
  user_id     varchar(160) not null,
  asset_id    varchar(160) not null,
  pack_id     varchar(128) not null default '',
  sticker_id  varchar(160) not null default '',
  used_at     timestamptz not null default now(),
  use_count   integer not null default 1,
  primary key (user_id, asset_id)
);
create index if not exists idx_im_sticker_recent_user on im_sticker_recent(user_id, used_at desc);

-- Custom stickers created from user chat images. Binary content stays in AIM's existing
-- object storage; this table only stores the stable asset identity and metadata.
create table if not exists im_sticker_custom_asset (
  asset_id      varchar(160) primary key,
  owner_user_id varchar(160) not null,
  url           text not null,
  format        varchar(32) not null default 'png',
  alt_text      varchar(256) not null default '',
  width         integer not null default 0,
  height        integer not null default 0,
  size_bytes    bigint not null default 0,
  sha256        varchar(64) not null default '',
  source_type   varchar(32) not null default 'chat_image',
  created_at    timestamptz not null default now()
);
create index if not exists idx_im_sticker_custom_owner on im_sticker_custom_asset(owner_user_id, created_at desc);